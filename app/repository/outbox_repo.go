package repository

import (
	"context"
	"fmt"
	"time"

	"github.com/viesloxy/ngawimusical-backend/app/model"
)

// Berkas ini berisi akses data efek samping transaksi: audit log, outbox, dan ledger stok.

// AuditLogRepository menyediakan akses data untuk audit log.
type AuditLogRepository interface {
	Create(ctx context.Context, tx DBTX, log *model.AuditLog) error
}

// OutboxRepository menyediakan akses data untuk outbox.
type OutboxRepository interface {
	Create(ctx context.Context, tx DBTX, outbox *model.Outbox) error
	// ClaimBatch menyewa baris yang jatuh tempo selama lease (jam database). Lease yang kedaluwarsa bisa diklaim ulang.
	ClaimBatch(ctx context.Context, tx DBTX, leaseOwner string, lease time.Duration, limit int) ([]model.Outbox, error)
	// MarkPublished dan MarkFailed hanya berhasil bila leaseOwner masih memegang baris; selain itu ErrLeaseLost.
	MarkPublished(ctx context.Context, tx DBTX, id string, leaseOwner string) error
	MarkFailed(ctx context.Context, tx DBTX, id string, leaseOwner string, reason string, retryIn time.Duration) error
}

// InventoryMovementRepository menyediakan akses data untuk ledger perubahan stok.
type InventoryMovementRepository interface {
	Create(ctx context.Context, tx DBTX, movement *model.InventoryMovement) error
}

// PostgresAuditLogRepository implementasi PostgreSQL untuk AuditLogRepository.
type PostgresAuditLogRepository struct {
	db DBTX
}

func NewPostgresAuditLogRepository(db DBTX) *PostgresAuditLogRepository {
	return &PostgresAuditLogRepository{db: db}
}

func (r *PostgresAuditLogRepository) Create(ctx context.Context, tx DBTX, log *model.AuditLog) error {
	exec := tx
	if exec == nil {
		exec = r.db
	}
	query := `
		INSERT INTO audit_logs (actor_id, action, resource_type, resource_id, request_id, changes, reason, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, clock_timestamp())
		RETURNING id, created_at`

	return exec.QueryRow(ctx, query,
		log.ActorID, log.Action, log.ResourceType, log.ResourceID, log.RequestID, log.Changes, log.Reason,
	).Scan(&log.ID, &log.CreatedAt)
}

// PostgresOutboxRepository implementasi PostgreSQL untuk OutboxRepository.
type PostgresOutboxRepository struct {
	db DBTX
}

func NewPostgresOutboxRepository(db DBTX) *PostgresOutboxRepository {
	return &PostgresOutboxRepository{db: db}
}

func (r *PostgresOutboxRepository) Create(ctx context.Context, tx DBTX, outbox *model.Outbox) error {
	exec := tx
	if exec == nil {
		exec = r.db
	}
	query := `
		INSERT INTO outbox (id, aggregate_id, aggregate_version, event_type, schema_version, payload, created_at, next_attempt_at)
		VALUES ($1, $2, $3, $4, $5, $6, clock_timestamp(), clock_timestamp())
		RETURNING created_at`

	return exec.QueryRow(ctx, query,
		outbox.ID, outbox.AggregateID, outbox.AggregateVersion, outbox.EventType, outbox.SchemaVersion, outbox.Payload,
	).Scan(&outbox.CreatedAt)
}

func (r *PostgresOutboxRepository) ClaimBatch(ctx context.Context, tx DBTX, leaseOwner string, lease time.Duration, limit int) ([]model.Outbox, error) {
	exec := tx
	if exec == nil {
		exec = r.db
	}
	query := `
		UPDATE outbox
		SET lease_owner = $1, lease_until = clock_timestamp() + make_interval(secs => $2)
		WHERE id IN (
			SELECT id FROM outbox
			WHERE published_at IS NULL AND next_attempt_at <= clock_timestamp() AND (lease_until IS NULL OR lease_until < clock_timestamp())
			ORDER BY created_at ASC
			LIMIT $3
			FOR UPDATE SKIP LOCKED
		)
		RETURNING id, aggregate_id, aggregate_version, event_type, schema_version, payload, lease_owner, lease_until, next_attempt_at, published_at, attempts, created_at`

	rows, err := exec.Query(ctx, query, leaseOwner, lease.Seconds(), limit)
	if err != nil {
		return nil, fmt.Errorf("claim outbox: %w", err)
	}
	defer rows.Close()

	var list []model.Outbox
	for rows.Next() {
		var o model.Outbox
		if err := rows.Scan(
			&o.ID, &o.AggregateID, &o.AggregateVersion, &o.EventType, &o.SchemaVersion,
			&o.Payload, &o.LeaseOwner, &o.LeaseUntil, &o.NextAttemptAt, &o.PublishedAt, &o.Attempts, &o.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan outbox: %w", err)
		}
		list = append(list, o)
	}
	return list, rows.Err()
}

func (r *PostgresOutboxRepository) MarkPublished(ctx context.Context, tx DBTX, id string, leaseOwner string) error {
	exec := tx
	if exec == nil {
		exec = r.db
	}
	tag, err := exec.Exec(ctx, `
		UPDATE outbox SET published_at = clock_timestamp(), lease_owner = NULL, lease_until = NULL, last_error = NULL
		WHERE id = $1 AND lease_owner = $2 AND published_at IS NULL`, id, leaseOwner)
	if err != nil {
		return fmt.Errorf("mark published: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrLeaseLost
	}
	return nil
}

func (r *PostgresOutboxRepository) MarkFailed(ctx context.Context, tx DBTX, id string, leaseOwner string, reason string, retryIn time.Duration) error {
	exec := tx
	if exec == nil {
		exec = r.db
	}
	tag, err := exec.Exec(ctx, `
		UPDATE outbox
		SET attempts = attempts + 1, last_error = $3, lease_owner = NULL, lease_until = NULL,
		    next_attempt_at = clock_timestamp() + make_interval(secs => $4)
		WHERE id = $1 AND lease_owner = $2 AND published_at IS NULL`, id, leaseOwner, reason, retryIn.Seconds())
	if err != nil {
		return fmt.Errorf("mark failed: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrLeaseLost
	}
	return nil
}

// PostgresInventoryMovementRepository implementasi PostgreSQL untuk InventoryMovementRepository.
type PostgresInventoryMovementRepository struct {
	db DBTX
}

func NewPostgresInventoryMovementRepository(db DBTX) *PostgresInventoryMovementRepository {
	return &PostgresInventoryMovementRepository{db: db}
}

func (r *PostgresInventoryMovementRepository) Create(ctx context.Context, tx DBTX, movement *model.InventoryMovement) error {
	exec := tx
	if exec == nil {
		exec = r.db
	}
	query := `
		INSERT INTO inventory_movements (operation_id, tier_id, booking_id, movement_type, delta_held, delta_sold, delta_retired, reason, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, clock_timestamp())
		RETURNING id, created_at`

	return exec.QueryRow(ctx, query,
		movement.OperationID, movement.TierID, movement.BookingID, movement.MovementType,
		movement.DeltaHeld, movement.DeltaSold, movement.DeltaRetired, movement.Reason,
	).Scan(&movement.ID, &movement.CreatedAt)
}

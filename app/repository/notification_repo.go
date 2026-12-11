package repository

import (
	"context"
	"fmt"
	"time"

	"github.com/viesloxy/ngawimusical-backend/app/model"
)

// NotificationRepository menyediakan akses data notification_deliveries dan consumer_receipts.
type NotificationRepository interface {
	// ClaimDelivery membuat baris delivery bila belum ada, lalu menyewanya selama lease bila state masih
	// PENDING atau UNKNOWN dan tidak sedang disewa proses lain. d diisi dengan baris di database.
	// claimed=false berarti baris sudah final (lihat d.State) atau masih disewa proses lain.
	ClaimDelivery(ctx context.Context, tx DBTX, d *model.NotificationDelivery, lease time.Duration) (claimed bool, err error)
	// FinishDelivery menyimpan state akhir percobaan dan melepas lease.
	FinishDelivery(ctx context.Context, tx DBTX, id int64, state string, providerMessageID *string) error
	// CreateReceipt menandai event selesai diproses consumer. Aman dipanggil ulang.
	CreateReceipt(ctx context.Context, tx DBTX, consumer, eventID string) error
}

type notificationPostgres struct{}

func NewNotificationRepository() NotificationRepository { return notificationPostgres{} }

func (notificationPostgres) ClaimDelivery(ctx context.Context, tx DBTX, d *model.NotificationDelivery, lease time.Duration) (bool, error) {
	if _, err := tx.Exec(ctx, `
		INSERT INTO notification_deliveries (event_id, user_id, channel, recipient, subject, body, provider_key)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (event_id, channel, recipient) DO NOTHING`,
		d.EventID, d.UserID, d.Channel, d.Recipient, d.Subject, d.Body, d.ProviderKey,
	); err != nil {
		return false, fmt.Errorf("buat delivery: %w", err)
	}

	// Satu UPDATE: berhasil hanya bila baris bisa disewa. Kolom claimed membedakan hasil tanpa query kedua.
	var claimed bool
	err := tx.QueryRow(ctx, `
		WITH claim AS (
			UPDATE notification_deliveries
			SET lease_until = clock_timestamp() + make_interval(secs => $4), attempts = attempts + 1, updated_at = clock_timestamp()
			WHERE event_id = $1 AND channel = $2 AND recipient = $3
			  AND state IN ('PENDING', 'UNKNOWN') AND (lease_until IS NULL OR lease_until < clock_timestamp())
			RETURNING id, state, provider_key, attempts
		)
		SELECT id, state, provider_key, attempts, true FROM claim
		UNION ALL
		SELECT id, state, provider_key, attempts, false FROM notification_deliveries
		WHERE event_id = $1 AND channel = $2 AND recipient = $3 AND NOT EXISTS (SELECT 1 FROM claim)`,
		d.EventID, d.Channel, d.Recipient, lease.Seconds(),
	).Scan(&d.ID, &d.State, &d.ProviderKey, &d.Attempts, &claimed)
	if err != nil {
		return false, fmt.Errorf("klaim delivery: %w", err)
	}
	return claimed, nil
}

func (notificationPostgres) FinishDelivery(ctx context.Context, tx DBTX, id int64, state string, providerMessageID *string) error {
	tag, err := tx.Exec(ctx, `
		UPDATE notification_deliveries
		SET state = $2, provider_message_id = COALESCE($3, provider_message_id), lease_until = NULL, updated_at = clock_timestamp()
		WHERE id = $1`, id, state, providerMessageID)
	if err != nil {
		return fmt.Errorf("selesaikan delivery: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (notificationPostgres) CreateReceipt(ctx context.Context, tx DBTX, consumer, eventID string) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO consumer_receipts (consumer, event_id) VALUES ($1, $2)
		ON CONFLICT (consumer, event_id) DO NOTHING`, consumer, eventID); err != nil {
		return fmt.Errorf("buat receipt: %w", err)
	}
	return nil
}

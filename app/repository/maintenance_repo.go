package repository

import (
	"context"
	"fmt"
)

// PurgeResult adalah jumlah baris yang dihapus per tabel.
type PurgeResult struct {
	IdempotencyRecords int64
	RefreshTokens      int64
	ActionTokens       int64
}

// MaintenanceRepository membersihkan data yang sudah lewat masa simpan.
type MaintenanceRepository interface {
	// PurgeExpired menghapus paling banyak limit baris per tabel: record idempotensi lewat retention_until,
	// serta refresh token dan token aksi yang kedaluwarsa lebih dari sehari.
	PurgeExpired(ctx context.Context, tx DBTX, limit int) (PurgeResult, error)
}

type maintenancePostgres struct{}

func NewMaintenanceRepository() MaintenanceRepository { return maintenancePostgres{} }

func (maintenancePostgres) PurgeExpired(ctx context.Context, tx DBTX, limit int) (PurgeResult, error) {
	var res PurgeResult
	for _, job := range []struct {
		name  string
		query string
		out   *int64
	}{
		{"idempotency_records", `DELETE FROM idempotency_records WHERE ctid IN (
			SELECT ctid FROM idempotency_records WHERE retention_until < clock_timestamp() LIMIT $1)`, &res.IdempotencyRecords},
		{"refresh_tokens", `DELETE FROM refresh_tokens WHERE ctid IN (
			SELECT ctid FROM refresh_tokens WHERE expires_at < clock_timestamp() - interval '1 day' LIMIT $1)`, &res.RefreshTokens},
		{"identity_action_tokens", `DELETE FROM identity_action_tokens WHERE ctid IN (
			SELECT ctid FROM identity_action_tokens WHERE expires_at < clock_timestamp() - interval '1 day' LIMIT $1)`, &res.ActionTokens},
	} {
		tag, err := tx.Exec(ctx, job.query, limit)
		if err != nil {
			return res, fmt.Errorf("purge %s: %w", job.name, err)
		}
		*job.out = tag.RowsAffected()
	}
	return res, nil
}

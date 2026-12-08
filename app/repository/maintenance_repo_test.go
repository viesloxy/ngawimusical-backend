package repository_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/viesloxy/ngawimusical-backend/app/repository"
)

func TestPurgeExpiredRemovesOnlyDataPastRetention(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()
	user := createTestUser(t, repository.NewUserRepository(), pool)

	old, fresh := uuid.NewString(), uuid.NewString()
	hash := func() string { return uuid.NewString() + uuid.NewString()[:28] } // CHAR(64)
	oldTok, freshTok, oldAct, freshAct := hash(), hash(), hash(), hash()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("siapkan data: %v", err)
		}
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM idempotency_records WHERE idempotency_key IN ($1,$2)`, old, fresh)
		_, _ = pool.Exec(context.Background(), `DELETE FROM refresh_tokens WHERE token_hash IN ($1,$2)`, oldTok, freshTok)
		_, _ = pool.Exec(context.Background(), `DELETE FROM identity_action_tokens WHERE token_hash IN ($1,$2)`, oldAct, freshAct)
	})

	const idem = `INSERT INTO idempotency_records (user_id, operation_scope, idempotency_key, request_hash, retention_until)
		VALUES ($1, 'uji', $2, 'h', clock_timestamp() + $3::interval)`
	exec(idem, user.ID, old, "-1 hour")
	exec(idem, user.ID, fresh, "30 days")

	const rt = `INSERT INTO refresh_tokens (user_id, token_hash, family_id, expires_at)
		VALUES ($1, $2, gen_random_uuid(), clock_timestamp() + $3::interval)`
	exec(rt, user.ID, oldTok, "-3 days")
	exec(rt, user.ID, freshTok, "7 days")

	const act = `INSERT INTO identity_action_tokens (user_id, token_hash, purpose, expires_at)
		VALUES ($1, $2, 'VERIFY_EMAIL', clock_timestamp() + $3::interval)`
	exec(act, user.ID, oldAct, "-3 days")
	exec(act, user.ID, freshAct, "1 hour")

	res, err := repository.NewMaintenanceRepository().PurgeExpired(ctx, pool, 1000)
	if err != nil {
		t.Fatalf("PurgeExpired: %v", err)
	}
	if res.IdempotencyRecords < 1 || res.RefreshTokens < 1 || res.ActionTokens < 1 {
		t.Errorf("hasil=%+v; masing-masing minimal 1 baris terhapus", res)
	}

	count := func(q string, args ...any) (n int) {
		pool.QueryRow(ctx, q, args...).Scan(&n)
		return
	}
	if count(`SELECT count(*) FROM idempotency_records WHERE idempotency_key = $1`, old) != 0 ||
		count(`SELECT count(*) FROM refresh_tokens WHERE token_hash = $1`, oldTok) != 0 ||
		count(`SELECT count(*) FROM identity_action_tokens WHERE token_hash = $1`, oldAct) != 0 {
		t.Error("data melewati retensi harus terhapus")
	}
	if count(`SELECT count(*) FROM idempotency_records WHERE idempotency_key = $1`, fresh) != 1 ||
		count(`SELECT count(*) FROM refresh_tokens WHERE token_hash = $1`, freshTok) != 1 ||
		count(`SELECT count(*) FROM identity_action_tokens WHERE token_hash = $1`, freshAct) != 1 {
		t.Error("data yang masih berlaku tidak boleh terhapus")
	}
}

func TestPurgeExpiredHonorsBatchLimit(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()
	user := createTestUser(t, repository.NewUserRepository(), pool)
	keys := []string{uuid.NewString(), uuid.NewString(), uuid.NewString()}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM idempotency_records WHERE user_id = $1`, user.ID)
	})
	for _, k := range keys {
		pool.Exec(ctx, `INSERT INTO idempotency_records (user_id, operation_scope, idempotency_key, request_hash, retention_until)
			VALUES ($1, 'uji', $2, 'h', clock_timestamp() - interval '1 hour')`, user.ID, k)
	}

	res, err := repository.NewMaintenanceRepository().PurgeExpired(ctx, pool, 1)
	if err != nil || res.IdempotencyRecords > 1 {
		t.Errorf("res=%+v err=%v; limit 1 tidak boleh menghapus lebih dari satu per tabel", res, err)
	}
}

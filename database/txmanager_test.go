package database

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/viesloxy/ngawimusical-backend/app/repository"
	"github.com/viesloxy/ngawimusical-backend/helper"
)

func requireBusy(t *testing.T, err error) {
	t.Helper()
	var appErr *helper.AppError
	if !errors.As(err, &appErr) || appErr.Status != http.StatusServiceUnavailable || appErr.Code != "SYSTEM_BUSY" || !appErr.Retryable {
		t.Fatalf("err=%v; want 503 SYSTEM_BUSY retryable", err)
	}
}

func TestTxManagerMapsLockTimeoutToSystemBusy(t *testing.T) {
	pool := openMigrateTestPool(t)
	ctx := context.Background()
	const key = 0x7a7a7a01

	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, key); err != nil {
		t.Fatal(err)
	}

	err = NewTxManager(pool, 0).WithTx(ctx, func(ctx context.Context, tx repository.DBTX) error {
		_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, key) // menunggu lebih dari lock_timeout
		return err
	})
	requireBusy(t, err)
}

func TestTxManagerAppliesOverallDeadline(t *testing.T) {
	pool := openMigrateTestPool(t)
	txm := NewTxManager(pool, 2).WithDeadline(150 * time.Millisecond)

	start := time.Now()
	err := txm.WithTx(context.Background(), func(ctx context.Context, tx repository.DBTX) error {
		_, err := tx.Exec(ctx, `SELECT pg_sleep(0.8)`)
		return err
	})

	requireBusy(t, err)
	if time.Since(start) > 600*time.Millisecond {
		t.Errorf("transaksi berjalan %v; deadline 150ms harus memotongnya", time.Since(start))
	}
}

func TestTxManagerRollsBackWritesWhenCallbackFails(t *testing.T) {
	pool := openMigrateTestPool(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS zz_tx_probe (id INT)`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DROP TABLE IF EXISTS zz_tx_probe`) })

	boom := errors.New("boom")
	err := NewTxManager(pool, 0).WithTx(ctx, func(ctx context.Context, tx repository.DBTX) error {
		if _, err := tx.Exec(ctx, `INSERT INTO zz_tx_probe VALUES (1)`); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err=%v; want boom", err)
	}
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM zz_tx_probe`).Scan(&n)
	if n != 0 {
		t.Errorf("baris tersimpan=%d; want 0 (rollback)", n)
	}
}

func TestTxManagerRetriesSerializationFailureOnlyWithWithTx(t *testing.T) {
	pool := openMigrateTestPool(t)
	failOnce := func(calls *int) repository.TxFunc {
		return func(ctx context.Context, tx repository.DBTX) error {
			*calls++
			if *calls == 1 {
				return &pgconn.PgError{Code: "40001"}
			}
			return nil
		}
	}

	var withTx, once int
	if err := NewTxManager(pool, 2).WithTx(context.Background(), failOnce(&withTx)); err != nil || withTx != 2 {
		t.Errorf("WithTx: err=%v calls=%d; want nil dan 2", err, withTx)
	}
	if err := NewTxManager(pool, 2).WithTxOnce(context.Background(), failOnce(&once)); err == nil || once != 1 {
		t.Errorf("WithTxOnce: err=%v calls=%d; want error dan 1", err, once)
	}
}

package database

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/viesloxy/ngawimusical-backend/app/repository"
	"github.com/viesloxy/ngawimusical-backend/config"
	"github.com/viesloxy/ngawimusical-backend/helper"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// NewPostgres membuat connection pool PostgreSQL sesuai batas yang ada di konfigurasi.
func NewPostgres(ctx context.Context, cfg config.DBConfig) (*pgxpool.Pool, error) {
	poolCfg, err := pgxpool.ParseConfig(cfg.DSN())
	if err != nil {
		return nil, fmt.Errorf("parse konfigurasi postgres: %w", err)
	}

	poolCfg.MaxConns = cfg.MaxConns
	poolCfg.MinConns = cfg.MinConns
	poolCfg.MaxConnLifetime = cfg.MaxConnLifetime
	poolCfg.MaxConnIdleTime = cfg.MaxConnIdleTime
	poolCfg.ConnConfig.ConnectTimeout = cfg.ConnectTimeout
	poolCfg.ConnConfig.RuntimeParams["timezone"] = "UTC"
	poolCfg.ConnConfig.RuntimeParams["statement_timeout"] = cfg.StatementTimeout.String()
	poolCfg.ConnConfig.RuntimeParams["lock_timeout"] = cfg.LockTimeout.String()

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, fmt.Errorf("buat connection pool postgres: %w", err)
	}

	pingCtx, cancel := context.WithTimeout(ctx, cfg.ConnectTimeout)
	defer cancel()

	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}

	return pool, nil
}

// migrationLockKey adalah kunci advisory lock yang membuat migrasi berjalan satu proses pada satu waktu.
const migrationLockKey int64 = 0x4e474157494d55

// Migrate menjalankan seluruh file migrasi SQL yang belum tercatat di schema_migrations.
// Semua migrasi yang tertunda berjalan dalam satu transaksi dan atomik: bila satu gagal, tidak ada yang tersimpan.
// Advisory lock berlaku selama transaksi, jadi API, worker, dan scheduler yang start bersamaan saling menunggu,
// dan lock otomatis lepas bila proses mati.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	return applyMigrations(ctx, pool, migrationFiles, "migrations", "schema_migrations")
}

func applyMigrations(ctx context.Context, pool *pgxpool.Pool, fsys fs.FS, dir, tracker string) error {
	table := pgx.Identifier{tracker}.Sanitize()

	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("mulai transaksi migrasi: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	// Pool runtime memasang lock_timeout dan statement_timeout pendek untuk query transaksi.
	// Keduanya tidak cocok untuk migrasi: menunggu proses lain dan DDL pada tabel besar bisa lebih lama.
	for _, q := range []string{`SET LOCAL lock_timeout = 0`, `SET LOCAL statement_timeout = 0`} {
		if _, err := tx.Exec(ctx, q); err != nil {
			return fmt.Errorf("atur batas waktu migrasi: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, migrationLockKey); err != nil {
		return fmt.Errorf("ambil advisory lock migrasi: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS `+table+` (
			version VARCHAR(255) PRIMARY KEY,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
		)`); err != nil {
		return fmt.Errorf("buat tabel %s: %w", tracker, err)
	}
	if _, err := tx.Exec(ctx, `ALTER TABLE `+table+` ADD COLUMN IF NOT EXISTS checksum CHAR(64)`); err != nil {
		return fmt.Errorf("tambah kolom checksum: %w", err)
	}

	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return fmt.Errorf("baca folder migrasi: %w", err)
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Name() < entries[j].Name()
	})

	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".sql") {
			continue
		}

		content, err := fs.ReadFile(fsys, path.Join(dir, name))
		if err != nil {
			return fmt.Errorf("baca migrasi %s: %w", name, err)
		}
		sum := migrationChecksum(content)

		var stored *string
		err = tx.QueryRow(ctx, `SELECT checksum FROM `+table+` WHERE version = $1`, name).Scan(&stored)
		switch {
		case err == nil && stored == nil:
			// Dicatat sebelum kolom checksum ada: percayai isi saat ini dan catat.
			if _, err := tx.Exec(ctx, `UPDATE `+table+` SET checksum = $2 WHERE version = $1`, name, sum); err != nil {
				return fmt.Errorf("catat checksum %s: %w", name, err)
			}
		case err == nil && *stored != sum:
			return fmt.Errorf("migrasi %s berubah setelah diterapkan: buat file migrasi baru, jangan ubah yang lama", name)
		case err == nil:
			// sudah diterapkan dan cocok
		case errors.Is(err, pgx.ErrNoRows):
			if _, err := tx.Exec(ctx, string(content)); err != nil {
				return fmt.Errorf("jalankan migrasi %s: %w", name, err)
			}
			if _, err := tx.Exec(ctx, `INSERT INTO `+table+` (version, checksum) VALUES ($1, $2)`, name, sum); err != nil {
				return fmt.Errorf("catat migrasi %s: %w", name, err)
			}
		default:
			return fmt.Errorf("periksa status migrasi %s: %w", name, err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit migrasi: %w", err)
	}
	return nil
}

// migrationChecksum menghitung SHA-256 isi migrasi dengan akhir baris dinormalkan,
// agar checkout Windows (CRLF) dan Linux (LF) menghasilkan nilai yang sama.
func migrationChecksum(content []byte) string {
	normalized := strings.ReplaceAll(string(content), "\r\n", "\n")
	sum := sha256.Sum256([]byte(normalized))
	return hex.EncodeToString(sum[:])
}

// TxManager menjalankan pekerjaan usecase dalam transaksi PostgreSQL.
type TxManager struct {
	pool       *pgxpool.Pool
	maxRetries int
	deadline   time.Duration
}

func NewTxManager(pool *pgxpool.Pool, maxRetries int) *TxManager {
	if maxRetries < 0 {
		maxRetries = 0
	}
	return &TxManager{pool: pool, maxRetries: maxRetries}
}

// WithDeadline membatasi total waktu satu pemanggilan WithTx/WithTxOnce, termasuk antrean koneksi,
// seluruh retry, dan backoff. Nol berarti tanpa batas tambahan selain konteks pemanggil.
func (m *TxManager) WithDeadline(d time.Duration) *TxManager {
	m.deadline = d
	return m
}

// WithRead menjalankan query baca langsung di pool tanpa BEGIN/COMMIT. Batas waktu dan pemetaan beban sama dengan WithTx.
func (m *TxManager) WithRead(ctx context.Context, fn repository.TxFunc) error {
	if m.deadline > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, m.deadline)
		defer cancel()
	}
	return mapBusy(fn(ctx, m.pool))
}

var _ repository.TxManager = (*TxManager)(nil)

func (m *TxManager) WithTx(ctx context.Context, fn repository.TxFunc) error {
	return m.run(ctx, fn, true)
}

func (m *TxManager) WithTxOnce(ctx context.Context, fn repository.TxFunc) error {
	return m.run(ctx, fn, false)
}

func (m *TxManager) run(ctx context.Context, fn repository.TxFunc, retry bool) error {
	if m.deadline > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, m.deadline)
		defer cancel()
	}
	return mapBusy(m.runWithRetry(ctx, fn, retry))
}

// mapBusy mengubah kegagalan karena beban (lock_timeout, statement_timeout, deadline) menjadi
// 503 SYSTEM_BUSY yang bisa diulang klien. Error lain dikembalikan apa adanya.
func mapBusy(err error) error {
	if err == nil {
		return nil
	}
	var pgErr *pgconn.PgError
	busy := errors.Is(err, context.DeadlineExceeded) ||
		(errors.As(err, &pgErr) && (pgErr.Code == "55P03" || pgErr.Code == "57014"))
	if !busy {
		return err
	}
	return helper.WrapAppError(err, http.StatusServiceUnavailable, "SYSTEM_BUSY", "Sistem sedang sibuk, coba lagi.").WithRetryable(true)
}

func (m *TxManager) runWithRetry(ctx context.Context, fn repository.TxFunc, retry bool) error {
	var lastErr error

	for attempt := 0; ; attempt++ {
		lastErr = m.runOnce(ctx, fn)
		if lastErr == nil {
			return nil
		}
		if !retry || attempt >= m.maxRetries || !isRetryable(lastErr) {
			return lastErr
		}

		backoff := time.Duration(1<<attempt) * 25 * time.Millisecond
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (m *TxManager) runOnce(ctx context.Context, fn repository.TxFunc) error {
	tx, err := m.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("mulai transaksi: %w", err)
	}

	defer func() {
		// Konteks baru agar rollback tetap jalan saat ctx habis, tetapi dibatasi agar tidak menahan koneksi.
		rbCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = tx.Rollback(rbCtx)
	}()

	if err := fn(ctx, tx); err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit transaksi: %w", err)
	}

	return nil
}

func isRetryable(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == "40001" || pgErr.Code == "40P01"
	}
	return false
}

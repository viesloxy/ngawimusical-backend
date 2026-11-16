package database

import (
	"context"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/viesloxy/ngawimusical-backend/config"
)

func openMigrateTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	cfg, err := config.Load()
	if err != nil {
		t.Skipf("konfigurasi tidak tersedia: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := NewPostgres(ctx, cfg.DB)
	if err != nil {
		t.Skipf("database test tidak tersedia: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// Proses lain yang sedang bermigrasi memegang advisory lock lebih lama dari lock_timeout runtime.
// Migrate harus menunggu, bukan gagal dengan 55P03.
func TestMigrateWaitsForAnotherMigratorInsteadOfTimingOut(t *testing.T) {
	pool := openMigrateTestPool(t)
	ctx := context.Background()

	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("mulai transaksi penahan: %v", err)
	}
	if _, err := holder.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, migrationLockKey); err != nil {
		t.Fatalf("ambil lock penahan: %v", err)
	}
	go func() {
		time.Sleep(1200 * time.Millisecond) // jauh di atas lock_timeout 250ms
		_ = holder.Rollback(context.Background())
	}()

	start := time.Now()
	if err := Migrate(ctx, pool); err != nil {
		t.Fatalf("Migrate harus menunggu lock, bukan gagal: %v", err)
	}
	if time.Since(start) < time.Second {
		t.Errorf("Migrate selesai dalam %v; seharusnya menunggu penahan lock", time.Since(start))
	}
}

// runIsolated menjalankan migrasi tiruan dengan tabel pelacak sendiri agar tidak mengganggu schema_migrations.
func runIsolated(t *testing.T, pool *pgxpool.Pool, files fstest.MapFS) error {
	t.Helper()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DROP TABLE IF EXISTS zz_mig_tracker_test, zz_mig_probe_test`)
	})
	return applyMigrations(context.Background(), pool, files, "m", "zz_mig_tracker_test")
}

func TestMigrateRejectsAppliedMigrationThatWasEdited(t *testing.T) {
	pool := openMigrateTestPool(t)
	files := fstest.MapFS{"m/001_a.sql": {Data: []byte(`CREATE TABLE zz_mig_probe_test (id INT);`)}}

	if err := runIsolated(t, pool, files); err != nil {
		t.Fatalf("migrasi pertama: %v", err)
	}
	if err := runIsolated(t, pool, files); err != nil {
		t.Fatalf("menjalankan ulang migrasi yang sama harus aman: %v", err)
	}

	files["m/001_a.sql"] = &fstest.MapFile{Data: []byte(`CREATE TABLE zz_mig_probe_test (id INT, extra INT);`)}
	err := runIsolated(t, pool, files)
	if err == nil || !strings.Contains(err.Error(), "berubah setelah diterapkan") {
		t.Errorf("err=%v; want penolakan migrasi yang diubah", err)
	}
}

func TestMigrateIgnoresLineEndingDifferencesInChecksum(t *testing.T) {
	pool := openMigrateTestPool(t)
	lf := fstest.MapFS{"m/001_a.sql": {Data: []byte("CREATE TABLE zz_mig_probe_test (\n id INT\n);\n")}}
	crlf := fstest.MapFS{"m/001_a.sql": {Data: []byte("CREATE TABLE zz_mig_probe_test (\r\n id INT\r\n);\r\n")}}

	if err := runIsolated(t, pool, lf); err != nil {
		t.Fatalf("migrasi LF: %v", err)
	}
	if err := runIsolated(t, pool, crlf); err != nil {
		t.Errorf("checkout CRLF tidak boleh dianggap perubahan: %v", err)
	}
}

func TestMigrateRollsBackAllPendingFilesWhenOneFails(t *testing.T) {
	pool := openMigrateTestPool(t)
	files := fstest.MapFS{
		"m/001_ok.sql":  {Data: []byte(`CREATE TABLE zz_mig_probe_test (id INT);`)},
		"m/002_bad.sql": {Data: []byte(`CREATE TABLE zz_mig_probe_test (id INT);`)}, // tabel sudah ada
	}

	if err := runIsolated(t, pool, files); err == nil {
		t.Fatal("migrasi kedua yang rusak harus gagal")
	}

	var exists bool
	pool.QueryRow(context.Background(), `SELECT to_regclass('zz_mig_probe_test') IS NOT NULL`).Scan(&exists)
	if exists {
		t.Error("migrasi 001 tidak boleh tersimpan bila 002 gagal")
	}
}

func TestMigrationsCreateIndexesForHotQueries(t *testing.T) {
	pool := openMigrateTestPool(t)
	if err := Migrate(context.Background(), pool); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	want := []string{
		"refresh_tokens_user_active", "refresh_tokens_family_active", "identity_action_tokens_user_open",
		"event_staff_user", "bookings_event_cursor", "inventory_movements_booking", "booking_changes_booking",
		"idempotency_records_retention", "refresh_tokens_expires", "identity_action_tokens_expires",
	}
	for _, name := range want {
		var ok bool
		if err := pool.QueryRow(context.Background(),
			`SELECT EXISTS (SELECT 1 FROM pg_indexes WHERE schemaname = current_schema() AND indexname = $1)`, name).Scan(&ok); err != nil {
			t.Fatalf("cek indeks %s: %v", name, err)
		}
		if !ok {
			t.Errorf("indeks %s tidak ada", name)
		}
	}
}

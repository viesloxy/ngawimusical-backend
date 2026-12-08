package repository_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/viesloxy/ngawimusical-backend/app/model"
	"github.com/viesloxy/ngawimusical-backend/app/repository"
)

func newOutboxRow(t *testing.T, repo repository.OutboxRepository, pool repository.DBTX) string {
	t.Helper()
	id := uuid.NewString()
	err := repo.Create(context.Background(), pool, &model.Outbox{
		ID: id, AggregateID: "uji:" + id[:8], AggregateVersion: 1, EventType: "UjiEvent", SchemaVersion: 1, Payload: []byte(`{}`),
	})
	if err != nil {
		t.Fatalf("buat outbox: %v", err)
	}
	return id
}

func claimedIDs(t *testing.T, repo repository.OutboxRepository, db repository.DBTX, owner string, lease time.Duration) map[string]model.Outbox {
	t.Helper()
	rows, err := repo.ClaimBatch(context.Background(), db, owner, lease, 1000)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	got := map[string]model.Outbox{}
	for _, r := range rows {
		got[r.ID] = r
	}
	return got
}

func TestOutboxClaimHoldsLeaseAndReclaimsAfterItExpires(t *testing.T) {
	pool := openTestPool(t)
	repo := repository.NewPostgresOutboxRepository(pool)
	id := newOutboxRow(t, repo, pool)
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM outbox WHERE id = $1`, id) })

	if _, ok := claimedIDs(t, repo, pool, "relay-a", 300*time.Millisecond)[id]; !ok {
		t.Fatal("relay-a harus mengklaim baris baru")
	}
	if _, ok := claimedIDs(t, repo, pool, "relay-b", time.Minute)[id]; ok {
		t.Error("baris yang masih dilease tidak boleh diklaim relay lain")
	}

	time.Sleep(450 * time.Millisecond)
	if _, ok := claimedIDs(t, repo, pool, "relay-b", time.Minute)[id]; !ok {
		t.Error("lease yang kedaluwarsa (relay mati) harus bisa diklaim ulang")
	}
}

func TestOutboxMarkPublishedRequiresCurrentLeaseOwner(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()
	repo := repository.NewPostgresOutboxRepository(pool)
	id := newOutboxRow(t, repo, pool)
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM outbox WHERE id = $1`, id) })
	claimedIDs(t, repo, pool, "relay-a", time.Minute)

	if err := repo.MarkPublished(ctx, pool, id, "relay-lain"); !errors.Is(err, repository.ErrLeaseLost) {
		t.Errorf("pemilik salah: err=%v; want ErrLeaseLost", err)
	}
	if err := repo.MarkPublished(ctx, pool, id, "relay-a"); err != nil {
		t.Errorf("pemilik lease: %v", err)
	}
	if _, ok := claimedIDs(t, repo, pool, "relay-b", time.Minute)[id]; ok {
		t.Error("baris terbit tidak boleh diklaim lagi")
	}
}

func TestOutboxMarkFailedCountsAttemptAndDelaysRetry(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()
	repo := repository.NewPostgresOutboxRepository(pool)
	id := newOutboxRow(t, repo, pool)
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM outbox WHERE id = $1`, id) })
	claimedIDs(t, repo, pool, "relay-a", time.Minute)

	if err := repo.MarkFailed(ctx, pool, id, "relay-a", "redis mati", 300*time.Millisecond); err != nil {
		t.Fatalf("MarkFailed: %v", err)
	}
	if err := repo.MarkFailed(ctx, pool, id, "relay-lain", "x", time.Second); !errors.Is(err, repository.ErrLeaseLost) {
		t.Errorf("MarkFailed pemilik salah: err=%v; want ErrLeaseLost", err)
	}

	if _, ok := claimedIDs(t, repo, pool, "relay-a", time.Minute)[id]; ok {
		t.Error("sebelum backoff habis baris tidak boleh diklaim")
	}
	time.Sleep(450 * time.Millisecond)
	row, ok := claimedIDs(t, repo, pool, "relay-a", time.Minute)[id]
	if !ok {
		t.Fatal("setelah backoff baris harus bisa diklaim lagi")
	}
	if row.Attempts != 1 {
		t.Errorf("attempts=%d; want 1", row.Attempts)
	}
}

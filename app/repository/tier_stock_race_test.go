package repository_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/viesloxy/ngawimusical-backend/app/model"
	"github.com/viesloxy/ngawimusical-backend/app/repository"
	"github.com/viesloxy/ngawimusical-backend/database"
)

// tierWithQuota membuat tier uji dengan kuota tertentu dan membersihkannya sebelum event dihapus.
func tierWithQuota(t *testing.T, pool *pgxpool.Pool, quota int) model.TicketTier {
	t.Helper()
	_, event, tier := createTestBookingFixture(t, pool)
	if _, err := pool.Exec(context.Background(), `UPDATE ticket_tiers SET quota = $1 WHERE id = $2`, quota, tier.ID); err != nil {
		t.Fatalf("atur kuota: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM ticket_tiers WHERE event_id = $1`, event.ID)
	})
	tier.Quota = quota
	return tier
}

// holdConcurrently menjalankan n request hold, masing-masing dalam transaksinya sendiri,
// dan baru dilepas bersamaan setelah semuanya siap.
func holdConcurrently(pool *pgxpool.Pool, tier model.TicketTier, n, quantity int) (ok, soldOut int, other []error) {
	txm := database.NewTxManager(pool, 0)
	start := make(chan struct{})
	results := make(chan error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results <- txm.WithTx(context.Background(), func(ctx context.Context, tx repository.DBTX) error {
				_, err := repository.NewPostgresTicketTierRepository(pool).HoldStock(ctx, tx, tier.ID, tier.EventID, quantity)
				return err
			})
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	for err := range results {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, repository.ErrSoldOut):
			soldOut++
		default:
			other = append(other, err)
		}
	}
	return
}

func heldCount(t *testing.T, pool *pgxpool.Pool, tierID int64) int {
	t.Helper()
	var held int
	if err := pool.QueryRow(context.Background(), `SELECT held_count FROM ticket_tiers WHERE id = $1`, tierID).Scan(&held); err != nil {
		t.Fatalf("baca held_count: %v", err)
	}
	return held
}

func TestHoldStockLastTicketGoesToExactlyOneOfManyConcurrentRequests(t *testing.T) {
	pool := openTestPool(t)
	tier := tierWithQuota(t, pool, 1)

	ok, soldOut, other := holdConcurrently(pool, tier, 100, 1)

	if len(other) > 0 {
		t.Fatalf("error tak terduga: %v", other[0])
	}
	if ok != 1 || soldOut != 99 {
		t.Errorf("sukses=%d sold_out=%d; want 1 dan 99", ok, soldOut)
	}
	if got := heldCount(t, pool, tier.ID); got != 1 {
		t.Errorf("held_count=%d; want 1", got)
	}
}

func TestHoldStockQuantityAboveRemainingIsRejectedWithoutPartialHold(t *testing.T) {
	pool := openTestPool(t)
	tier := tierWithQuota(t, pool, 1)

	ok, soldOut, other := holdConcurrently(pool, tier, 1, 2)

	if len(other) > 0 {
		t.Fatalf("error tak terduga: %v", other[0])
	}
	if ok != 0 || soldOut != 1 {
		t.Errorf("sukses=%d sold_out=%d; want 0 dan 1", ok, soldOut)
	}
	if got := heldCount(t, pool, tier.ID); got != 0 {
		t.Errorf("held_count=%d; want 0 (tidak boleh ada hold parsial)", got)
	}
}

func TestHoldStockTwoConcurrentPairsOnQuotaThreeNeverOversell(t *testing.T) {
	pool := openTestPool(t)
	tier := tierWithQuota(t, pool, 3)

	ok, soldOut, other := holdConcurrently(pool, tier, 2, 2)

	if len(other) > 0 {
		t.Fatalf("error tak terduga: %v", other[0])
	}
	if ok != 1 || soldOut != 1 {
		t.Errorf("sukses=%d sold_out=%d; want 1 dan 1", ok, soldOut)
	}
	if got := heldCount(t, pool, tier.ID); got != 2 {
		t.Errorf("held_count=%d; want 2", got)
	}
}

func TestDeleteTierRemovesDraftTierAndFkRejectsTierWithBookings(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()
	user, event, tier := createTestBookingFixture(t, pool)
	tiers := repository.NewPostgresTicketTierRepository(pool)

	// tier yang sudah punya booking ditolak FK (RESTRICT), bukan terhapus diam-diam
	now := time.Now().UTC()
	b := model.Booking{
		BookingCode: "BK-" + uuid.NewString()[:12], UserID: user.ID, EventID: event.ID, TierID: tier.ID, Quantity: 1,
		Status: model.BookingStatusHeld, UnitPriceAmount: tier.PriceAmount, UnitFeeAmount: tier.FeeAmount,
		TotalAmount: tier.PriceAmount + tier.FeeAmount, Currency: "IDR", ExpiresAt: now.Add(time.Hour), ReleaseAt: now.Add(2 * time.Hour), Version: 1,
	}
	if err := repository.NewPostgresBookingRepository(pool).Create(ctx, pool, &b); err != nil {
		t.Fatalf("buat booking: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM bookings WHERE id = $1`, b.ID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM ticket_tiers WHERE event_id = $1`, event.ID)
	})
	if err := tiers.Delete(ctx, pool, tier.ID); err == nil {
		t.Fatal("tier dengan booking tidak boleh terhapus")
	}

	pool.Exec(ctx, `DELETE FROM bookings WHERE id = $1`, b.ID)
	if err := tiers.Delete(ctx, pool, tier.ID); err != nil {
		t.Fatalf("hapus tier tanpa booking: %v", err)
	}
	if err := tiers.Delete(ctx, pool, tier.ID); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("hapus ulang: err=%v; want ErrNotFound", err)
	}
}

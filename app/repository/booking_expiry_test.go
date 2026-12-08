package repository_test

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/viesloxy/ngawimusical-backend/app/model"
	"github.com/viesloxy/ngawimusical-backend/app/repository"
	"github.com/viesloxy/ngawimusical-backend/app/usecase"
	"github.com/viesloxy/ngawimusical-backend/database"
)

// Uji ujung ke ujung pada PostgreSQL asli: hold yang lewat release_at dilepas oleh ExpireDue
// dan semua efeknya (stok, batas user, status, ledger, outbox) tercatat dalam satu transaksi.
func TestExpireDueOnRealDatabaseReleasesHoldAndWritesLedger(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()
	user, event, tier := createTestBookingFixture(t, pool)

	limits := repository.NewPostgresUserEventLimitRepository(pool)
	if _, err := limits.UpsertAndLock(ctx, pool, event.ID, user.ID, 4); err != nil {
		t.Fatalf("siapkan batas user: %v", err)
	}
	if err := limits.AddHeld(ctx, pool, event.ID, user.ID, 2); err != nil {
		t.Fatalf("tambah held user: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE ticket_tiers SET held_count = 2 WHERE id = $1`, tier.ID); err != nil {
		t.Fatalf("atur held tier: %v", err)
	}

	now := time.Now().UTC()
	booking := model.Booking{
		BookingCode: "BK-" + uuid.NewString()[:12], UserID: user.ID, EventID: event.ID, TierID: tier.ID,
		Quantity: 2, Status: model.BookingStatusHeld, UnitPriceAmount: tier.PriceAmount, UnitFeeAmount: tier.FeeAmount,
		TotalAmount: 2 * (tier.PriceAmount + tier.FeeAmount), Currency: "IDR",
		ExpiresAt: now.Add(-5 * time.Minute), ReleaseAt: now.Add(-3 * time.Minute), Version: 1,
	}
	bookings := repository.NewPostgresBookingRepository(pool)
	if err := bookings.Create(ctx, pool, &booking); err != nil {
		t.Fatalf("buat booking: %v", err)
	}
	id := strconv.FormatInt(booking.ID, 10)
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM inventory_movements WHERE booking_id = $1`, booking.ID)
		_, _ = pool.Exec(bg, `DELETE FROM outbox WHERE aggregate_id = $1`, "booking:"+id)
		_, _ = pool.Exec(bg, `DELETE FROM audit_logs WHERE resource_type = 'booking' AND resource_id = $1`, id)
		_, _ = pool.Exec(bg, `DELETE FROM bookings WHERE id = $1`, booking.ID)
		_, _ = pool.Exec(bg, `DELETE FROM user_event_limits WHERE event_id = $1`, event.ID)
	})

	uc := usecase.NewBookingUsecase(
		database.NewTxManager(pool, 0),
		repository.NewPostgresEventRepository(pool), repository.NewPostgresTicketTierRepository(pool),
		bookings, limits, repository.NewPostgresIdempotencyRepository(pool),
		repository.NewPostgresInventoryMovementRepository(pool), repository.NewPostgresOutboxRepository(pool),
		repository.NewPostgresAuditLogRepository(pool), 10*time.Minute, 2*time.Minute,
	)

	for i := 0; i < 2; i++ { // pemindaian kedua tidak boleh melepas stok lagi
		if _, err := uc.ExpireDue(ctx, 100); err != nil {
			t.Fatalf("ExpireDue #%d: %v", i+1, err)
		}
	}

	var status string
	var held, userHeld, moves, events int
	pool.QueryRow(ctx, `SELECT status FROM bookings WHERE id = $1`, booking.ID).Scan(&status)
	pool.QueryRow(ctx, `SELECT held_count FROM ticket_tiers WHERE id = $1`, tier.ID).Scan(&held)
	pool.QueryRow(ctx, `SELECT held FROM user_event_limits WHERE event_id = $1 AND user_id = $2`, event.ID, user.ID).Scan(&userHeld)
	pool.QueryRow(ctx, `SELECT count(*) FROM inventory_movements WHERE booking_id = $1 AND movement_type = 'RELEASE_EXPIRE'`, booking.ID).Scan(&moves)
	pool.QueryRow(ctx, `SELECT count(*) FROM outbox WHERE aggregate_id = $1 AND event_type = 'BookingExpired'`, "booking:"+id).Scan(&events)

	if status != model.BookingStatusExpired || held != 0 || userHeld != 0 || moves != 1 || events != 1 {
		t.Errorf("status=%s held=%d user_held=%d ledger=%d outbox=%d; want EXPIRED 0 0 1 1", status, held, userHeld, moves, events)
	}
}

func TestListActiveOfCancelledEventsReturnsOnlyActiveHoldsOfCancelledEvents(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()
	user, event, tier := createTestBookingFixture(t, pool)
	bookings := repository.NewPostgresBookingRepository(pool)

	now := time.Now().UTC()
	b := model.Booking{
		BookingCode: "BK-" + uuid.NewString()[:12], UserID: user.ID, EventID: event.ID, TierID: tier.ID,
		Quantity: 1, Status: model.BookingStatusHeld, UnitPriceAmount: tier.PriceAmount, UnitFeeAmount: tier.FeeAmount,
		TotalAmount: tier.PriceAmount + tier.FeeAmount, Currency: "IDR",
		ExpiresAt: now.Add(time.Hour), ReleaseAt: now.Add(2 * time.Hour), Version: 1,
	}
	if err := bookings.Create(ctx, pool, &b); err != nil {
		t.Fatalf("buat booking: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM bookings WHERE id = $1`, b.ID) })

	has := func() bool {
		list, err := bookings.ListActiveOfCancelledEvents(ctx, pool, 1000)
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		for _, x := range list {
			if x.ID == b.ID {
				return true
			}
		}
		return false
	}

	if has() {
		t.Fatal("event terbit: hold tidak boleh muncul")
	}
	pool.Exec(ctx, `UPDATE events SET status = 'CANCELLED' WHERE id = $1`, event.ID)
	if !has() {
		t.Fatal("event batal: hold aktif harus muncul")
	}
	pool.Exec(ctx, `UPDATE bookings SET status = 'CANCELLED' WHERE id = $1`, b.ID)
	if has() {
		t.Error("hold yang sudah dibatalkan tidak boleh muncul lagi")
	}
}

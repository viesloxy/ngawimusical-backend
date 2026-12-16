package repository_test

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/viesloxy/ngawimusical-backend/app/model"
	"github.com/viesloxy/ngawimusical-backend/app/repository"
	"github.com/viesloxy/ngawimusical-backend/app/usecase"
	"github.com/viesloxy/ngawimusical-backend/database"
	"github.com/viesloxy/ngawimusical-backend/helper"
)

func newHoldUsecase(pool *pgxpool.Pool) *usecase.BookingUsecase {
	return usecase.NewBookingUsecase(
		database.NewTxManager(pool, 2),
		repository.NewPostgresEventRepository(pool), repository.NewPostgresTicketTierRepository(pool),
		repository.NewPostgresBookingRepository(pool), repository.NewPostgresUserEventLimitRepository(pool),
		repository.NewPostgresIdempotencyRepository(pool), repository.NewPostgresInventoryMovementRepository(pool),
		repository.NewPostgresOutboxRepository(pool), repository.NewPostgresAuditLogRepository(pool),
		10*time.Minute, 2*time.Minute,
	)
}

func cleanupHolds(t *testing.T, pool *pgxpool.Pool, eventID int64) {
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM inventory_movements WHERE booking_id IN (SELECT id FROM bookings WHERE event_id = $1)`,
			`DELETE FROM outbox WHERE aggregate_id IN (SELECT 'booking:' || id FROM bookings WHERE event_id = $1)`,
			`DELETE FROM audit_logs WHERE resource_type = 'booking' AND resource_id IN (SELECT id::text FROM bookings WHERE event_id = $1)`,
			`DELETE FROM bookings WHERE event_id = $1`,
			`DELETE FROM user_event_limits WHERE event_id = $1`,
			`DELETE FROM idempotency_records WHERE operation_scope = 'booking:create:' || $1::bigint`,
			`DELETE FROM ticket_tiers WHERE event_id = $1`,
		} {
			if _, err := pool.Exec(context.Background(), q, eventID); err != nil {
				t.Errorf("bersihkan data uji: %v", err)
			}
		}
	})
}

func holdRequest(userID, eventID, tierID int64, quantity int, key string) usecase.CreateHoldRequestInternal {
	return usecase.CreateHoldRequestInternal{
		UserID: userID, EventID: eventID, TierID: tierID, Quantity: quantity, IdempotencyKey: key,
		RequestID: "req_uji", PayloadBytes: []byte(fmt.Sprintf(`{"tier_id":%d,"quantity":%d}`, tierID, quantity)),
	}
}

func appErrorCode(err error) string {
	var appErr *helper.AppError
	if errors.As(err, &appErr) {
		return appErr.Code
	}
	return fmt.Sprint(err)
}

// Booking, ledger, outbox, audit, dan idempotency tersimpan bersama; hold yang ditolak tidak meninggalkan jejak apa pun.
func TestCreateHoldWritesAllSideEffectsTogetherOrNothing(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()
	user, event, tier := createTestBookingFixture(t, pool)
	cleanupHolds(t, pool, event.ID)
	uc := newHoldUsecase(pool)

	count := func(q string, args ...any) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatalf("hitung: %v", err)
		}
		return n
	}

	// Tier yang tidak ada gagal setelah idempotency dan user limit ditulis: semuanya harus ikut rollback.
	if _, err := uc.CreateHold(ctx, holdRequest(user.ID, event.ID, tier.ID+1_000_000, 1, "hold-tier-hilang-01")); appErrorCode(err) != "RESOURCE_NOT_FOUND" {
		t.Errorf("tier tidak ada = %s; want RESOURCE_NOT_FOUND", appErrorCode(err))
	}
	if n := count(`SELECT (SELECT count(*) FROM idempotency_records WHERE user_id = $1) + (SELECT count(*) FROM user_event_limits WHERE user_id = $1)`, user.ID); n != 0 {
		t.Errorf("sisa baris setelah hold ditolak = %d; want 0", n)
	}

	first, err := uc.CreateHold(ctx, holdRequest(user.ID, event.ID, tier.ID, 4, "hold-atomik-000001"))
	if err != nil {
		t.Fatalf("hold: %v", err)
	}
	replay, err := uc.CreateHold(ctx, holdRequest(user.ID, event.ID, tier.ID, 4, "hold-atomik-000001"))
	if err != nil || replay.ID != first.ID {
		t.Errorf("replay = %+v, %v; want booking %d", replay, err, first.ID)
	}
	if _, err := uc.CreateHold(ctx, holdRequest(user.ID, event.ID, tier.ID, 1, "hold-atomik-000002")); appErrorCode(err) != "ACTIVE_HOLD_EXISTS" {
		t.Errorf("hold kedua = %s; want ACTIVE_HOLD_EXISTS", appErrorCode(err))
	}

	id := strconv.FormatInt(first.ID, 10)
	got := [5]int{
		count(`SELECT count(*) FROM bookings WHERE user_id = $1 AND status = 'HELD'`, user.ID),
		count(`SELECT count(*) FROM inventory_movements WHERE booking_id = $1 AND movement_type = 'HOLD' AND delta_held = 4`, first.ID),
		count(`SELECT count(*) FROM outbox WHERE aggregate_id = $1 AND event_type = 'BookingHeld'`, "booking:"+id),
		count(`SELECT count(*) FROM audit_logs WHERE resource_type = 'booking' AND resource_id = $1 AND action = 'booking.hold'`, id),
		count(`SELECT count(*) FROM idempotency_records WHERE user_id = $1 AND resource_id = $2 AND completed_at IS NOT NULL`, user.ID, id),
	}
	if got != [5]int{1, 1, 1, 1, 1} {
		t.Errorf("booking, ledger, outbox, audit, idempotency = %v; want semuanya 1", got)
	}
	if held := heldCount(t, pool, tier.ID); held != 4 {
		t.Errorf("held_count = %d; want 4", held)
	}
}

// Tiket terakhir lewat alur CreateHold penuh (bukan hanya HoldStock): tepat satu user yang menang.
func TestCreateHoldLastTicketGoesToExactlyOneUser(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()
	_, event, tier := createTestBookingFixture(t, pool)
	users := make([]model.User, 10)
	for i := range users {
		users[i] = createTestUser(t, repository.NewUserRepository(), pool)
	}
	cleanupHolds(t, pool, event.ID)
	if _, err := pool.Exec(ctx, `UPDATE ticket_tiers SET quota = 1 WHERE id = $1`, tier.ID); err != nil {
		t.Fatalf("atur kuota: %v", err)
	}
	uc := newHoldUsecase(pool)

	start := make(chan struct{})
	codes := make([]string, len(users))
	var wg sync.WaitGroup
	for i, u := range users {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := uc.CreateHold(ctx, holdRequest(u.ID, event.ID, tier.ID, 1, uuid.NewString()))
			codes[i] = "OK"
			if err != nil {
				codes[i] = appErrorCode(err)
			}
		}()
	}
	close(start)
	wg.Wait()

	tally := map[string]int{}
	for _, c := range codes {
		tally[c]++
	}
	if tally["OK"] != 1 || tally["SOLD_OUT"] != len(users)-1 {
		t.Errorf("hasil = %v; want 1 OK dan %d SOLD_OUT", tally, len(users)-1)
	}
	if held := heldCount(t, pool, tier.ID); held != 1 {
		t.Errorf("held_count = %d; want 1", held)
	}
}

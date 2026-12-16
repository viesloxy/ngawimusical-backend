package service_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/viesloxy/ngawimusical-backend/app/usecase"

	"github.com/gofiber/fiber/v2"

	"github.com/viesloxy/ngawimusical-backend/app/model"
	"github.com/viesloxy/ngawimusical-backend/app/repository"
	"github.com/viesloxy/ngawimusical-backend/app/service"
	"github.com/viesloxy/ngawimusical-backend/helper"
	"github.com/viesloxy/ngawimusical-backend/middleware"
)

type fakeBookingRepo struct {
	bookings map[int64]*model.Booking
	nextID   int64
	events   *fakeEventRepo // untuk ListActiveOfCancelledEvents
}

func newFakeBookingRepo() *fakeBookingRepo {
	return &fakeBookingRepo{
		bookings: make(map[int64]*model.Booking),
		nextID:   1,
	}
}

func (f *fakeBookingRepo) Create(ctx context.Context, tx repository.DBTX, b *model.Booking) error {
	// cek active hold constraint
	for _, existing := range f.bookings {
		if existing.UserID == b.UserID && existing.EventID == b.EventID && existing.IsActive() {
			return repository.ErrActiveHoldExists
		}
	}
	b.ID = f.nextID
	f.nextID++
	f.bookings[b.ID] = b
	return nil
}

func (f *fakeBookingRepo) GetByID(ctx context.Context, tx repository.DBTX, id int64) (*model.Booking, error) {
	b, ok := f.bookings[id]
	if !ok {
		return nil, repository.ErrNotFound
	}
	return b, nil
}

func (f *fakeBookingRepo) GetByIDForUpdate(ctx context.Context, tx repository.DBTX, id int64) (*model.Booking, error) {
	return f.GetByID(ctx, tx, id)
}

func (f *fakeBookingRepo) GetByBookingCode(ctx context.Context, tx repository.DBTX, code string) (*model.Booking, error) {
	for _, b := range f.bookings {
		if b.BookingCode == code {
			return b, nil
		}
	}
	return nil, repository.ErrNotFound
}

func (f *fakeBookingRepo) ListByUserID(ctx context.Context, tx repository.DBTX, userID int64, cursor *helper.Cursor, limit int) ([]model.Booking, error) {
	var list []model.Booking
	for _, b := range f.bookings {
		if b.UserID == userID {
			list = append(list, *b)
		}
	}
	return list, nil
}

func (f *fakeBookingRepo) ListByEventID(ctx context.Context, tx repository.DBTX, eventID int64, cursor *helper.Cursor, limit int) ([]model.Booking, error) {
	var list []model.Booking
	for _, b := range f.bookings {
		if b.EventID == eventID {
			list = append(list, *b)
		}
	}
	return list, nil
}

func (f *fakeBookingRepo) Update(ctx context.Context, tx repository.DBTX, booking *model.Booking) error {
	f.bookings[booking.ID] = booking
	return nil
}

func (f *fakeBookingRepo) UpdateStatus(ctx context.Context, tx repository.DBTX, id int64, status string, version int) error {
	b, ok := f.bookings[id]
	if !ok {
		return repository.ErrNotFound
	}
	b.Status = status
	b.Version++
	return nil
}

func (f *fakeBookingRepo) FindActiveByUserAndEvent(ctx context.Context, tx repository.DBTX, userID int64, eventID int64) (*model.Booking, error) {
	for _, b := range f.bookings {
		if b.UserID == userID && b.EventID == eventID && b.IsActive() {
			return b, nil
		}
	}
	return nil, repository.ErrNotFound
}

func (f *fakeBookingRepo) ListDueRelease(ctx context.Context, tx repository.DBTX, now time.Time, limit int) ([]model.Booking, error) {
	var list []model.Booking
	for _, b := range f.bookings {
		if b.IsActive() && !b.ReleaseAt.After(now) {
			list = append(list, *b)
		}
	}
	return list, nil
}

func (f *fakeBookingRepo) ListActiveOfCancelledEvents(ctx context.Context, tx repository.DBTX, limit int) ([]model.Booking, error) {
	var list []model.Booking
	for _, b := range f.bookings {
		if ev, ok := f.events.events[b.EventID]; ok && b.IsActive() && ev.Status == model.EventStatusCancelled {
			list = append(list, *b)
		}
	}
	return list, nil
}

func (f *fakeBookingRepo) GetDueForUpdate(ctx context.Context, tx repository.DBTX, id int64) (*model.Booking, error) {
	b, ok := f.bookings[id]
	if !ok || !b.IsActive() || b.ReleaseAt.After(time.Now()) {
		return nil, repository.ErrNotFound
	}
	return b, nil
}
func (f *fakeBookingRepo) ListActiveByEventID(ctx context.Context, tx repository.DBTX, eventID int64) ([]model.Booking, error) {
	return nil, nil
}
func (f *fakeBookingRepo) ListConfirmedByEventID(ctx context.Context, tx repository.DBTX, eventID int64) ([]model.Booking, error) {
	return nil, nil
}

type fakeUserLimitRepo struct {
	limits map[string]*model.UserEventLimit
}

func newFakeUserLimitRepo() *fakeUserLimitRepo {
	return &fakeUserLimitRepo{limits: make(map[string]*model.UserEventLimit)}
}

func (f *fakeUserLimitRepo) key(eventID, userID int64) string {
	return fmt.Sprintf("%d:%d", eventID, userID)
}

func (f *fakeUserLimitRepo) UpsertAndLock(ctx context.Context, tx repository.DBTX, eventID int64, userID int64, frozenMax int) (*model.UserEventLimit, error) {
	k := f.key(eventID, userID)
	lim, ok := f.limits[k]
	if !ok {
		lim = &model.UserEventLimit{
			EventID:        eventID,
			UserID:         userID,
			Held:           0,
			PurchasedTotal: 0,
			FrozenMax:      frozenMax,
			UpdatedAt:      time.Now().UTC(),
		}
		f.limits[k] = lim
	}
	return lim, nil
}

func (f *fakeUserLimitRepo) AddHeld(ctx context.Context, tx repository.DBTX, eventID int64, userID int64, delta int) error {
	k := f.key(eventID, userID)
	lim := f.limits[k]
	if lim.Held+lim.PurchasedTotal+delta > lim.FrozenMax {
		return repository.ErrUserLimitExceeded
	}
	lim.Held += delta
	return nil
}

func (f *fakeUserLimitRepo) SubtractHeld(ctx context.Context, tx repository.DBTX, eventID int64, userID int64, delta int) error {
	k := f.key(eventID, userID)
	lim, ok := f.limits[k]
	if ok && lim != nil {
		lim.Held -= delta
	}
	return nil
}

func (f *fakeUserLimitRepo) AddPurchasedTotal(ctx context.Context, tx repository.DBTX, eventID int64, userID int64, delta int) error {
	k := f.key(eventID, userID)
	lim, ok := f.limits[k]
	if ok && lim != nil {
		lim.Held -= delta
		lim.PurchasedTotal += delta
	}
	return nil
}

func (f *fakeUserLimitRepo) GetByEventAndUser(ctx context.Context, tx repository.DBTX, eventID int64, userID int64) (*model.UserEventLimit, error) {
	k := f.key(eventID, userID)
	lim, ok := f.limits[k]
	if !ok {
		return nil, repository.ErrNotFound
	}
	return lim, nil
}

type fakeIdempotencyRepo struct {
	records map[string]*model.IdempotencyRecord
}

func newFakeIdempotencyRepo() *fakeIdempotencyRepo {
	return &fakeIdempotencyRepo{records: make(map[string]*model.IdempotencyRecord)}
}

func (f *fakeIdempotencyRepo) key(userID int64, scope, k string) string {
	return fmt.Sprintf("%d:%s:%s", userID, scope, k)
}

func (f *fakeIdempotencyRepo) InsertOrGet(ctx context.Context, tx repository.DBTX, record *model.IdempotencyRecord) (*model.IdempotencyRecord, bool, error) {
	k := f.key(record.UserID, record.OperationScope, record.IdempotencyKey)
	existing, ok := f.records[k]
	if ok {
		if existing.RequestHash != record.RequestHash {
			return nil, false, repository.ErrIdempotencyKeyReused
		}
		return existing, false, nil
	}
	f.records[k] = record
	return record, true, nil
}

func (f *fakeIdempotencyRepo) Complete(ctx context.Context, tx repository.DBTX, userID int64, scope string, key string, responseStatus int, responseBody []byte, resourceID string) error {
	k := f.key(userID, scope, key)
	rec := f.records[k]
	now := time.Now().UTC()
	rec.ResponseStatus = &responseStatus
	rec.ResponseBody = responseBody
	rec.ResourceID = &resourceID
	rec.CompletedAt = &now
	return nil
}

// fakeInventoryRepo meniru UNIQUE (operation_id, tier_id, movement_type) pada inventory_movements.
type fakeInventoryRepo struct {
	seen  map[string]bool
	moves []model.InventoryMovement
}

func (f *fakeInventoryRepo) Create(ctx context.Context, tx repository.DBTX, m *model.InventoryMovement) error {
	if f.seen == nil {
		f.seen = map[string]bool{}
	}
	if len(m.OperationID) > 128 { // inventory_movements.operation_id VARCHAR(128)
		return fmt.Errorf("operation_id %d karakter melebihi VARCHAR(128)", len(m.OperationID))
	}
	k := fmt.Sprintf("%s|%d|%s", m.OperationID, m.TierID, m.MovementType)
	if f.seen[k] {
		return fmt.Errorf("pelanggaran unik inventory_movements: %s", k)
	}
	f.seen[k] = true
	f.moves = append(f.moves, *m)
	return nil
}

type bookingStack struct {
	app       *fiber.App
	uc        *usecase.BookingUsecase
	events    *fakeEventRepo
	tiers     *fakeTierRepo
	bookings  *fakeBookingRepo
	limits    *fakeUserLimitRepo
	inventory *fakeInventoryRepo
}

func newBookingStack() *bookingStack {
	app := fiber.New(fiber.Config{
		ErrorHandler: helper.ErrorHandler,
	})

	st := &bookingStack{
		app:       app,
		events:    newFakeEventRepo(),
		tiers:     newFakeTierRepo(),
		bookings:  newFakeBookingRepo(),
		limits:    newFakeUserLimitRepo(),
		inventory: &fakeInventoryRepo{},
	}

	st.bookings.events = st.events
	st.uc = usecase.NewBookingUsecase(
		&noopTxMgr{}, st.events, st.tiers, st.bookings, st.limits, newFakeIdempotencyRepo(),
		st.inventory, &fakeOutboxRepo{}, &fakeAuditRepo{}, 10*time.Minute, 2*time.Minute,
	)
	svc := service.NewBookingService(st.uc, []byte("test-secret-at-least-32-bytes-long!"))

	// Middleware inject test actor
	app.Use(func(c *fiber.Ctx) error {
		userID := int64(1)
		if h := c.Get("X-Test-User"); h != "" {
			fmt.Sscan(h, &userID)
		}
		middleware.SetActor(c, middleware.Actor{
			UserID: userID,
			Role:   "attendee",
		})
		return c.Next()
	})

	api := app.Group("/api/v1")
	svc.Register(api, passGuards)

	return st
}

func setupBookingTestApp() (*fiber.App, *fakeEventRepo, *fakeTierRepo, *fakeBookingRepo) {
	st := newBookingStack()
	return st.app, st.events, st.tiers, st.bookings
}

func TestBookingService_CreateHold_Success(t *testing.T) {
	app, eventRepo, tierRepo, _ := setupBookingTestApp()

	now := time.Now().UTC()
	eventRepo.events[1] = &model.Event{
		ID:                1,
		Code:              "evt_1",
		Status:            model.EventStatusPublished,
		SaleControl:       model.SaleControlEnabled,
		MaxTicketsPerUser: 4,
		SaleOpenAt:        now.Add(-1 * time.Hour),
		SaleCloseAt:       now.Add(2 * time.Hour),
	}

	tierRepo.tiers[1] = &model.TicketTier{
		ID:          1,
		EventID:     1,
		Code:        "VIP",
		PriceAmount: 100000,
		FeeAmount:   5000,
		Quota:       10,
		HeldCount:   0,
	}

	payload := `{"event_id":1,"tier_id":1,"quantity":2}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/bookings", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "random-idempotency-key-12345")

	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}

	if resp.StatusCode != http.StatusCreated {
		t.Errorf("status = %d; want 201 Created", resp.StatusCode)
	}

	// Replay request dengan key dan payload sama
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/bookings", strings.NewReader(payload))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Idempotency-Key", "random-idempotency-key-12345")

	resp2, err := app.Test(req2)
	if err != nil {
		t.Fatalf("replay failed: %v", err)
	}
	if resp2.StatusCode != http.StatusCreated {
		t.Errorf("replay status = %d; want 201 Created", resp2.StatusCode)
	}
}

func TestBookingService_CreateHold_SoldOut(t *testing.T) {
	app, eventRepo, tierRepo, _ := setupBookingTestApp()

	now := time.Now().UTC()
	eventRepo.events[1] = &model.Event{
		ID:                1,
		Status:            model.EventStatusPublished,
		SaleControl:       model.SaleControlEnabled,
		MaxTicketsPerUser: 4,
		SaleOpenAt:        now.Add(-1 * time.Hour),
		SaleCloseAt:       now.Add(2 * time.Hour),
	}

	tierRepo.tiers[1] = &model.TicketTier{
		ID:        1,
		EventID:   1,
		Quota:     1,
		HeldCount: 1, // stok habis
	}

	payload := `{"event_id":1,"tier_id":1,"quantity":1}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/bookings", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "random-idempotency-key-soldout")

	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}

	if resp.StatusCode != http.StatusConflict {
		t.Errorf("status = %d; want 409 Conflict (SOLD_OUT)", resp.StatusCode)
	}
}

func TestBookingService_CancelHold(t *testing.T) {
	app, eventRepo, tierRepo, bookingRepo := setupBookingTestApp()
	eventRepo.events[1] = &model.Event{ID: 1, Status: model.EventStatusPublished}

	tierRepo.tiers[1] = &model.TicketTier{
		ID:        1,
		HeldCount: 2,
	}

	bookingRepo.bookings[1] = &model.Booking{
		ID:          1,
		BookingCode: "bkg_test",
		UserID:      1,
		EventID:     1,
		TierID:      1,
		Quantity:    2,
		Status:      model.BookingStatusHeld,
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/bookings/1/cancel", nil)
	req.Header.Set("Idempotency-Key", "cancel-key-0000000001")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("cancel failed: %v", err)
	}

	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d; want 200 OK", resp.StatusCode)
	}

	if bookingRepo.bookings[1].Status != model.BookingStatusCancelled {
		t.Errorf("status = %s; want CANCELLED", bookingRepo.bookings[1].Status)
	}

	if tierRepo.tiers[1].HeldCount != 0 {
		t.Errorf("held_count = %d; want 0", tierRepo.tiers[1].HeldCount)
	}
}

func openEventWithTier(eventRepo *fakeEventRepo, tierRepo *fakeTierRepo) *model.Event {
	now := time.Now().UTC()
	ev := &model.Event{
		ID: 1, Status: model.EventStatusPublished, SaleControl: model.SaleControlEnabled,
		MaxTicketsPerUser: 4, SaleOpenAt: now.Add(-time.Hour), SaleCloseAt: now.Add(2 * time.Hour),
	}
	eventRepo.events[1] = ev
	tierRepo.tiers[1] = &model.TicketTier{ID: 1, EventID: 1, PriceAmount: 100000, Quota: 10}
	return ev
}

func postHold(t *testing.T, app *fiber.App, user, key string) int {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/bookings", strings.NewReader(`{"event_id":1,"tier_id":1,"quantity":1}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", key)
	req.Header.Set("X-Test-User", user)
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("request gagal: %v", err)
	}
	return resp.StatusCode
}

func postCancel(t *testing.T, app *fiber.App, key string) int {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/bookings/1/cancel", nil)
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("request gagal: %v", err)
	}
	return resp.StatusCode
}

func TestCreateHoldReplayStillWorksAfterSaleIsPaused(t *testing.T) {
	app, eventRepo, tierRepo, _ := setupBookingTestApp()
	ev := openEventWithTier(eventRepo, tierRepo)

	if got := postHold(t, app, "1", "replay-key-000000001"); got != http.StatusCreated {
		t.Fatalf("hold pertama = %d; want 201", got)
	}
	ev.SaleControl = model.SaleControlPaused

	if got := postHold(t, app, "1", "replay-key-000000001"); got != http.StatusCreated {
		t.Errorf("replay setelah sale dijeda = %d; want 201 (hasil lama)", got)
	}
}

func TestCreateHoldSameKeyFromDifferentUsersDoesNotCollide(t *testing.T) {
	app, eventRepo, tierRepo, _ := setupBookingTestApp()
	openEventWithTier(eventRepo, tierRepo)

	if got := postHold(t, app, "1", "shared-key-0000000001"); got != http.StatusCreated {
		t.Fatalf("user 1 = %d; want 201", got)
	}
	if got := postHold(t, app, "2", "shared-key-0000000001"); got != http.StatusCreated {
		t.Errorf("user 2 dengan key sama = %d; want 201", got)
	}
}

func TestCancelHoldRetryWithSameKeyReturnsSameResult(t *testing.T) {
	app, eventRepo, tierRepo, bookingRepo := setupBookingTestApp()
	eventRepo.events[1] = &model.Event{ID: 1, Status: model.EventStatusPublished}
	tierRepo.tiers[1] = &model.TicketTier{ID: 1, HeldCount: 1}
	bookingRepo.bookings[1] = &model.Booking{ID: 1, UserID: 1, EventID: 1, TierID: 1, Quantity: 1, Status: model.BookingStatusHeld}

	if got := postCancel(t, app, "cancel-key-0000000002"); got != http.StatusOK {
		t.Fatalf("cancel pertama = %d; want 200", got)
	}
	if got := postCancel(t, app, "cancel-key-0000000002"); got != http.StatusOK {
		t.Errorf("retry key sama = %d; want 200", got)
	}
	if tierRepo.tiers[1].HeldCount != 0 {
		t.Errorf("held_count = %d; stok tidak boleh dilepas dua kali", tierRepo.tiers[1].HeldCount)
	}
}

func TestCancelHoldReturnsCancelledBooking(t *testing.T) {
	app, eventRepo, tierRepo, bookingRepo := setupBookingTestApp()
	eventRepo.events[1] = &model.Event{ID: 1, Status: model.EventStatusPublished}
	tierRepo.tiers[1] = &model.TicketTier{ID: 1, HeldCount: 1}
	bookingRepo.bookings[1] = &model.Booking{ID: 1, UserID: 1, EventID: 1, TierID: 1, Quantity: 1, Status: model.BookingStatusHeld}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/bookings/1/cancel", nil)
	req.Header.Set("Idempotency-Key", "cancel-key-0000000003")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("request gagal: %v", err)
	}
	var body struct {
		Data model.BookingResponse `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.StatusCode != http.StatusOK || body.Data.ID != 1 || body.Data.Status != model.BookingStatusCancelled {
		t.Errorf("= %d %+v; want 200 dengan booking 1 berstatus CANCELLED", resp.StatusCode, body.Data)
	}
}

func TestCancelHoldWithoutIdempotencyKeyReturns422(t *testing.T) {
	app, _, _, _ := setupBookingTestApp()
	if got := postCancel(t, app, ""); got != http.StatusUnprocessableEntity {
		t.Errorf("tanpa key = %d; want 422", got)
	}
}

func TestCreateHoldAndCancelAcceptMaximumLengthIdempotencyKey(t *testing.T) {
	app, eventRepo, tierRepo, bookingRepo := setupBookingTestApp()
	openEventWithTier(eventRepo, tierRepo)
	key := strings.Repeat("k", 128)

	if got := postHold(t, app, "1", key); got != http.StatusCreated {
		t.Fatalf("hold dengan key 128 karakter = %d; want 201", got)
	}
	bookingRepo.bookings[1].ID = 1
	if got := postCancel(t, app, key); got != http.StatusOK {
		t.Errorf("cancel dengan key 128 karakter = %d; want 200", got)
	}
}

func dueHeldBooking(st *bookingStack, releaseIn time.Duration) *model.Booking {
	openEventWithTier(st.events, st.tiers)
	st.tiers.tiers[1].HeldCount = 2
	st.limits.limits["1:1"] = &model.UserEventLimit{EventID: 1, UserID: 1, Held: 2, FrozenMax: 4}
	b := &model.Booking{
		ID: 1, UserID: 1, EventID: 1, TierID: 1, Quantity: 2, Status: model.BookingStatusHeld,
		ExpiresAt: time.Now().Add(releaseIn - 2*time.Minute), ReleaseAt: time.Now().Add(releaseIn),
	}
	st.bookings.bookings[1] = b
	return b
}

func TestExpireDueReleasesStockAndLetsUserHoldAgain(t *testing.T) {
	st := newBookingStack()
	b := dueHeldBooking(st, -time.Minute)

	n, err := st.uc.ExpireDue(context.Background(), 10)
	if err != nil {
		t.Fatalf("ExpireDue: %v", err)
	}
	if n != 1 || b.Status != model.BookingStatusExpired {
		t.Fatalf("expired=%d status=%s; want 1 dan EXPIRED", n, b.Status)
	}
	if st.tiers.tiers[1].HeldCount != 0 {
		t.Errorf("tier held_count=%d; want 0", st.tiers.tiers[1].HeldCount)
	}
	if st.limits.limits["1:1"].Held != 0 {
		t.Errorf("user held=%d; want 0", st.limits.limits["1:1"].Held)
	}
	if len(st.inventory.moves) != 1 || st.inventory.moves[0].MovementType != model.MovementReleaseExpire || st.inventory.moves[0].DeltaHeld != -2 {
		t.Errorf("ledger = %+v; want satu RELEASE_EXPIRE delta_held -2", st.inventory.moves)
	}
	if got := postHold(t, st.app, "1", "after-expiry-key-00001"); got != http.StatusCreated {
		t.Errorf("hold baru setelah expiry = %d; want 201", got)
	}
}

func TestExpireDueLeavesBookingStillInsideGracePeriod(t *testing.T) {
	st := newBookingStack()
	b := dueHeldBooking(st, time.Minute)

	n, err := st.uc.ExpireDue(context.Background(), 10)
	if err != nil || n != 0 {
		t.Fatalf("n=%d err=%v; want 0 dan nil", n, err)
	}
	if b.Status != model.BookingStatusHeld || st.tiers.tiers[1].HeldCount != 2 {
		t.Errorf("booking dalam masa grace tidak boleh disentuh: status=%s held=%d", b.Status, st.tiers.tiers[1].HeldCount)
	}
}

func TestExpireDueTwiceReleasesStockOnlyOnce(t *testing.T) {
	st := newBookingStack()
	dueHeldBooking(st, -time.Minute)

	st.uc.ExpireDue(context.Background(), 10)
	n, err := st.uc.ExpireDue(context.Background(), 10)

	if err != nil || n != 0 {
		t.Fatalf("pemindaian kedua n=%d err=%v; want 0 dan nil", n, err)
	}
	if st.tiers.tiers[1].HeldCount != 0 || len(st.inventory.moves) != 1 {
		t.Errorf("held=%d moves=%d; want 0 dan 1", st.tiers.tiers[1].HeldCount, len(st.inventory.moves))
	}
}

func TestReleaseHoldsOfCancelledEventsFreesStockAndLeavesOthersAlone(t *testing.T) {
	st := newBookingStack()
	b := dueHeldBooking(st, time.Hour) // hold masih berlaku, belum jatuh tempo
	st.events.events[1].Status = model.EventStatusCancelled
	// booking di event lain yang masih terbit tidak boleh disentuh
	st.events.events[2] = &model.Event{ID: 2, Status: model.EventStatusPublished}
	other := &model.Booking{ID: 2, UserID: 2, EventID: 2, TierID: 2, Quantity: 1, Status: model.BookingStatusHeld, ReleaseAt: time.Now().Add(time.Hour)}
	st.bookings.bookings[2] = other

	n, err := st.uc.ReleaseHoldsOfCancelledEvents(context.Background(), 10)

	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v; want 1", n, err)
	}
	if b.Status != model.BookingStatusCancelled || st.tiers.tiers[1].HeldCount != 0 || st.limits.limits["1:1"].Held != 0 {
		t.Errorf("status=%s tier_held=%d user_held=%d; want CANCELLED 0 0", b.Status, st.tiers.tiers[1].HeldCount, st.limits.limits["1:1"].Held)
	}
	if len(st.inventory.moves) != 1 || st.inventory.moves[0].MovementType != model.MovementReleaseCancel || st.inventory.moves[0].DeltaHeld != -2 {
		t.Errorf("ledger=%+v; want satu RELEASE_CANCEL delta_held -2", st.inventory.moves)
	}
	if other.Status != model.BookingStatusHeld {
		t.Error("booking event lain tidak boleh dibatalkan")
	}

	if n, _ := st.uc.ReleaseHoldsOfCancelledEvents(context.Background(), 10); n != 0 || len(st.inventory.moves) != 1 {
		t.Errorf("putaran kedua n=%d moves=%d; want 0 dan 1 (tidak melepas dua kali)", n, len(st.inventory.moves))
	}
}

// holdResult mengirim create hold untuk user 1 dan mengembalikan status HTTP beserta error.code.
func holdResult(t *testing.T, app *fiber.App, key, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/bookings", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", key)
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("request gagal: %v", err)
	}
	var out helper.ErrorResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return resp.StatusCode, out.Error.Code
}

// Hold aktif yang sudah menghabiskan batas akun tetap dijawab ACTIVE_HOLD_EXISTS, bukan USER_LIMIT_EXCEEDED:
// klien harus diarahkan ke hold yang ada, bukan diberi tahu kuotanya habis.
func TestCreateHoldConflictCodes(t *testing.T) {
	app, eventRepo, tierRepo, _ := setupBookingTestApp()
	ev := openEventWithTier(eventRepo, tierRepo)
	ev.MaxTicketsPerUser = 2

	if status, code := holdResult(t, app, "conflict-key-00000001", `{"event_id":1,"tier_id":1,"quantity":3}`); status != 409 || code != "USER_LIMIT_EXCEEDED" {
		t.Errorf("melebihi batas = %d %s; want 409 USER_LIMIT_EXCEEDED", status, code)
	}
	if status, code := holdResult(t, app, "conflict-key-00000002", `{"event_id":1,"tier_id":1,"quantity":2}`); status != 201 {
		t.Fatalf("hold pertama = %d %s; want 201", status, code)
	}
	if status, code := holdResult(t, app, "conflict-key-00000003", `{"event_id":1,"tier_id":1,"quantity":1}`); status != 409 || code != "ACTIVE_HOLD_EXISTS" {
		t.Errorf("hold kedua = %d %s; want 409 ACTIVE_HOLD_EXISTS", status, code)
	}
	if status, code := holdResult(t, app, "conflict-key-00000002", `{"event_id":1,"tier_id":1,"quantity":1}`); status != 409 || code != "IDEMPOTENCY_KEY_REUSED" {
		t.Errorf("key sama payload beda = %d %s; want 409 IDEMPOTENCY_KEY_REUSED", status, code)
	}
}

func TestCreateHoldUnknownOrForeignTierReturns404(t *testing.T) {
	app, eventRepo, tierRepo, _ := setupBookingTestApp()
	openEventWithTier(eventRepo, tierRepo)
	tierRepo.tiers[2] = &model.TicketTier{ID: 2, EventID: 99, PriceAmount: 1000, Quota: 10}

	for i, tier := range []int{2, 12345} {
		status, code := holdResult(t, app, fmt.Sprintf("unknown-tier-key-%04d", i), fmt.Sprintf(`{"event_id":1,"tier_id":%d,"quantity":1}`, tier))
		if status != 404 || code != "RESOURCE_NOT_FOUND" {
			t.Errorf("tier %d = %d %s; want 404 RESOURCE_NOT_FOUND", tier, status, code)
		}
	}
}

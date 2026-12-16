package service_test

import (
	"context"
	"encoding/json"
	"github.com/viesloxy/ngawimusical-backend/app/usecase"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"

	"github.com/viesloxy/ngawimusical-backend/app/model"
	"github.com/viesloxy/ngawimusical-backend/app/repository"
	"github.com/viesloxy/ngawimusical-backend/app/service"
	"github.com/viesloxy/ngawimusical-backend/helper"
	"github.com/viesloxy/ngawimusical-backend/middleware"
)

// Fake repository implementations for EventService tests
type fakeEventRepo struct {
	events map[int64]*model.Event
	nextID int64
}

func newFakeEventRepo() *fakeEventRepo {
	return &fakeEventRepo{
		events: make(map[int64]*model.Event),
		nextID: 1,
	}
}

func (f *fakeEventRepo) Create(ctx context.Context, tx repository.DBTX, e *model.Event) error {
	e.ID = f.nextID
	f.nextID++
	f.events[e.ID] = e
	return nil
}

func (f *fakeEventRepo) GetByID(ctx context.Context, tx repository.DBTX, id int64) (*model.Event, error) {
	e, ok := f.events[id]
	if !ok {
		return nil, repository.ErrNotFound
	}
	return e, nil
}

func (f *fakeEventRepo) GetByCode(ctx context.Context, tx repository.DBTX, code string) (*model.Event, error) {
	for _, e := range f.events {
		if e.Code == code {
			return e, nil
		}
	}
	return nil, repository.ErrNotFound
}

func (f *fakeEventRepo) GetByIDForShare(ctx context.Context, tx repository.DBTX, id int64) (*model.Event, error) {
	return f.GetByID(ctx, tx, id)
}

func (f *fakeEventRepo) GetByIDForUpdate(ctx context.Context, tx repository.DBTX, id int64) (*model.Event, error) {
	return f.GetByID(ctx, tx, id)
}

func (f *fakeEventRepo) ListPublished(ctx context.Context, tx repository.DBTX, cursor *helper.Cursor, limit int) ([]model.Event, error) {
	var list []model.Event
	for _, e := range f.events {
		if e.Status == model.EventStatusPublished {
			list = append(list, *e)
		}
	}
	return list, nil
}

func (f *fakeEventRepo) Update(ctx context.Context, tx repository.DBTX, event *model.Event) error {
	f.events[event.ID] = event
	return nil
}

func (f *fakeEventRepo) UpdateStatus(ctx context.Context, tx repository.DBTX, id int64, status string, version int) error {
	e, ok := f.events[id]
	if !ok {
		return repository.ErrNotFound
	}
	e.Status = status
	e.Version++
	return nil
}

func (f *fakeEventRepo) UpdateSaleControl(ctx context.Context, tx repository.DBTX, id int64, saleControl string, version int) error {
	e, ok := f.events[id]
	if !ok {
		return repository.ErrNotFound
	}
	e.SaleControl = saleControl
	e.Version++
	return nil
}

type fakeTierRepo struct {
	tiers  map[int64]*model.TicketTier
	nextID int64
}

func newFakeTierRepo() *fakeTierRepo {
	return &fakeTierRepo{
		tiers:  make(map[int64]*model.TicketTier),
		nextID: 1,
	}
}

func (f *fakeTierRepo) Create(ctx context.Context, tx repository.DBTX, t *model.TicketTier) error {
	t.ID = f.nextID
	f.nextID++
	f.tiers[t.ID] = t
	return nil
}

func (f *fakeTierRepo) GetByID(ctx context.Context, tx repository.DBTX, id int64) (*model.TicketTier, error) {
	t, ok := f.tiers[id]
	if !ok {
		return nil, repository.ErrNotFound
	}
	return t, nil
}

func (f *fakeTierRepo) GetByIDForUpdate(ctx context.Context, tx repository.DBTX, id int64) (*model.TicketTier, error) {
	return f.GetByID(ctx, tx, id)
}

func (f *fakeTierRepo) ListByEventID(ctx context.Context, tx repository.DBTX, eventID int64) ([]model.TicketTier, error) {
	var list []model.TicketTier
	for _, t := range f.tiers {
		if t.EventID == eventID {
			list = append(list, *t)
		}
	}
	return list, nil
}

func (f *fakeTierRepo) Delete(ctx context.Context, tx repository.DBTX, id int64) error {
	if _, ok := f.tiers[id]; !ok {
		return repository.ErrNotFound
	}
	delete(f.tiers, id)
	return nil
}

func (f *fakeTierRepo) Update(ctx context.Context, tx repository.DBTX, tier *model.TicketTier) error {
	f.tiers[tier.ID] = tier
	return nil
}

func (f *fakeTierRepo) HoldStock(ctx context.Context, tx repository.DBTX, tierID int64, eventID int64, quantity int) (*model.TicketTier, error) {
	t, ok := f.tiers[tierID]
	if !ok || t.EventID != eventID {
		return nil, repository.ErrNotFound
	}
	if t.AvailableCount() < quantity {
		return nil, repository.ErrSoldOut
	}
	t.HeldCount += quantity
	return t, nil
}

func (f *fakeTierRepo) ReleaseHeldStock(ctx context.Context, tx repository.DBTX, tierID int64, quantity int) error {
	t, ok := f.tiers[tierID]
	if !ok {
		return repository.ErrNotFound
	}
	t.HeldCount -= quantity
	return nil
}

func (f *fakeTierRepo) ConfirmSale(ctx context.Context, tx repository.DBTX, tierID int64, quantity int) error {
	t, ok := f.tiers[tierID]
	if !ok {
		return repository.ErrNotFound
	}
	t.HeldCount -= quantity
	t.SoldCount += quantity
	return nil
}

func (f *fakeTierRepo) RetireRefund(ctx context.Context, tx repository.DBTX, tierID int64, quantity int) error {
	t, ok := f.tiers[tierID]
	if !ok {
		return repository.ErrNotFound
	}
	t.SoldCount -= quantity
	t.RetiredCount += quantity
	return nil
}

func (f *fakeTierRepo) SumQuotaByEventID(ctx context.Context, tx repository.DBTX, eventID int64) (int, error) {
	total := 0
	for _, t := range f.tiers {
		if t.EventID == eventID {
			total += t.Quota
		}
	}
	return total, nil
}

type fakeAuditRepo struct{}

func (f *fakeAuditRepo) Create(ctx context.Context, tx repository.DBTX, log *model.AuditLog) error {
	return nil
}

type fakeOutboxRepo struct{}

func (f *fakeOutboxRepo) Create(ctx context.Context, tx repository.DBTX, o *model.Outbox) error {
	return nil
}
func (f *fakeOutboxRepo) ClaimBatch(ctx context.Context, tx repository.DBTX, leaseOwner string, lease time.Duration, limit int) ([]model.Outbox, error) {
	return nil, nil
}
func (f *fakeOutboxRepo) MarkFailed(ctx context.Context, tx repository.DBTX, id string, leaseOwner string, reason string, retryIn time.Duration) error {
	return nil
}
func (f *fakeOutboxRepo) MarkPublished(ctx context.Context, tx repository.DBTX, id, leaseOwner string) error {
	return nil
}

type fakeStaffRepo struct{}

func (f *fakeStaffRepo) Create(ctx context.Context, tx repository.DBTX, s *model.EventStaff) error {
	return nil
}
func (f *fakeStaffRepo) GetByEventAndUser(ctx context.Context, tx repository.DBTX, eventID, userID int64) (*model.EventStaff, error) {
	return nil, repository.ErrNotFound
}
func (f *fakeStaffRepo) ListByEventID(ctx context.Context, tx repository.DBTX, eventID int64) ([]model.EventStaff, error) {
	return nil, nil
}
func (f *fakeStaffRepo) IsStaffAssigned(ctx context.Context, tx repository.DBTX, eventID, userID int64, staffRole string) (bool, error) {
	return false, nil
}

type noopTxMgr struct{}

func (m *noopTxMgr) WithTx(ctx context.Context, fn repository.TxFunc) error {
	return fn(ctx, nil)
}
func (m *noopTxMgr) WithTxOnce(ctx context.Context, fn repository.TxFunc) error {
	return fn(ctx, nil)
}

func (m *noopTxMgr) WithRead(ctx context.Context, fn repository.TxFunc) error { return fn(ctx, nil) }

func setupEventTestApp() (*fiber.App, *fakeEventRepo, *fakeTierRepo) {
	app := fiber.New(fiber.Config{
		ErrorHandler: helper.ErrorHandler,
	})

	eventRepo := newFakeEventRepo()
	tierRepo := newFakeTierRepo()
	auditRepo := &fakeAuditRepo{}
	outboxRepo := &fakeOutboxRepo{}
	staffRepo := &fakeStaffRepo{}
	txMgr := &noopTxMgr{}

	uc := usecase.NewEventUsecase(txMgr, eventRepo, tierRepo, staffRepo, auditRepo, outboxRepo)
	svc := service.NewEventService(uc, []byte("test-secret-at-least-32-bytes-long!"))

	api := app.Group("/api/v1")
	svc.Register(api, passGuards)

	return app, eventRepo, tierRepo
}

func TestEventService_ListPublished(t *testing.T) {
	app, eventRepo, _ := setupEventTestApp()

	// Tambahkan 1 event published dan 1 draft
	eventRepo.events[1] = &model.Event{
		ID:            1,
		Code:          "evt_published",
		Title:         "Konser Rock Ngawi",
		Status:        model.EventStatusPublished,
		SaleControl:   model.SaleControlEnabled,
		VenueCapacity: 1000,
		CreatedAt:     time.Now().UTC(),
	}
	eventRepo.events[2] = &model.Event{
		ID:            2,
		Code:          "evt_draft",
		Title:         "Konser Jazz Solo",
		Status:        model.EventStatusDraft,
		SaleControl:   model.SaleControlEnabled,
		VenueCapacity: 500,
		CreatedAt:     time.Now().UTC(),
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/events", nil)
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}

	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d; want %d", resp.StatusCode, http.StatusOK)
	}

	var body struct {
		Data struct {
			Items []model.EventListResponse `json:"items"`
		} `json:"data"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&body)

	if len(body.Data.Items) != 1 {
		t.Errorf("got %d published events; want 1", len(body.Data.Items))
	}
	if len(body.Data.Items) > 0 && body.Data.Items[0].Code != "evt_published" {
		t.Errorf("got event code %s; want evt_published", body.Data.Items[0].Code)
	}
}

func TestEventService_CreateEvent_Auth(t *testing.T) {
	app, _, _ := setupEventTestApp()

	// Tanpa middleware Actor -> Unauthenticated (401)
	payload := `{"title":"Konser Test","venue":"Stadion Ngawi","venue_capacity":1000,"max_tickets_per_user":4,"sale_open_at":"2026-12-01T00:00:00Z","sale_close_at":"2026-12-01T12:00:00Z","starts_at":"2026-12-01T18:00:00Z","ends_at":"2026-12-01T22:00:00Z"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/events", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")

	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}

	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("status = %d; want 401 Unauthenticated", resp.StatusCode)
	}
}

func TestEventService_CreateEvent_WithActor(t *testing.T) {
	app := fiber.New(fiber.Config{
		ErrorHandler: helper.ErrorHandler,
	})

	eventRepo := newFakeEventRepo()
	tierRepo := newFakeTierRepo()
	uc := usecase.NewEventUsecase(&noopTxMgr{}, eventRepo, tierRepo, &fakeStaffRepo{}, &fakeAuditRepo{}, &fakeOutboxRepo{})
	svc := service.NewEventService(uc, []byte("test-secret-at-least-32-bytes-long!"))

	// Inject middleware actor palsu
	app.Use(func(c *fiber.Ctx) error {
		middleware.SetActor(c, middleware.Actor{
			UserID: 10,
			Role:   "organizer",
		})
		return c.Next()
	})

	api := app.Group("/api/v1")
	svc.Register(api, passGuards)

	payload := `{"title":"Konser Test","venue":"Stadion Ngawi","venue_capacity":1000,"max_tickets_per_user":4,"sale_open_at":"2026-12-01T00:00:00Z","sale_close_at":"2026-12-01T12:00:00Z","starts_at":"2026-12-01T18:00:00Z","ends_at":"2026-12-01T22:00:00Z"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/events", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")

	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}

	if resp.StatusCode != http.StatusCreated {
		t.Errorf("status = %d; want 201 Created", resp.StatusCode)
	}
}

// newEventAppAs membuat app event dengan aktor palsu. Aktor nil berarti pengunjung anonim.
func newEventAppAs(actor *middleware.Actor, events ...*model.Event) (*fiber.App, *fakeEventRepo) {
	app := fiber.New(fiber.Config{ErrorHandler: helper.ErrorHandler})

	eventRepo := newFakeEventRepo()
	for _, e := range events {
		eventRepo.events[e.ID] = e
	}
	uc := usecase.NewEventUsecase(&noopTxMgr{}, eventRepo, newFakeTierRepo(), &fakeStaffRepo{}, &fakeAuditRepo{}, &fakeOutboxRepo{})
	svc := service.NewEventService(uc, []byte("test-secret-at-least-32-bytes-long!"))

	if actor != nil {
		app.Use(func(c *fiber.Ctx) error {
			middleware.SetActor(c, *actor)
			return c.Next()
		})
	}
	svc.Register(app.Group("/api/v1"), passGuards)
	return app, eventRepo
}

func TestCancelEventByOtherOrganizerReturns404(t *testing.T) {
	event := &model.Event{ID: 1, OrganizerID: 10, Status: model.EventStatusPublished, Version: 1}
	app, _ := newEventAppAs(&middleware.Actor{UserID: 99, Role: model.RoleOrganizer}, event)

	resp, _ := postJSON(t, app, "/api/v1/events/1/cancel", `{"reason":"alasan uji"}`, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("organizer lain harus 404, dapat %d", resp.StatusCode)
	}
}

func TestCancelEventByAttendeeReturns403(t *testing.T) {
	event := &model.Event{ID: 1, OrganizerID: 10, Status: model.EventStatusPublished, Version: 1}
	app, _ := newEventAppAs(&middleware.Actor{UserID: 99, Role: model.RoleAttendee}, event)

	resp, _ := postJSON(t, app, "/api/v1/events/1/cancel", `{"reason":"alasan uji"}`, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("attendee harus 403, dapat %d", resp.StatusCode)
	}
}

func TestListTiersOfDraftEventHiddenFromPublic(t *testing.T) {
	event := &model.Event{ID: 1, OrganizerID: 10, Status: model.EventStatusDraft, Version: 1}
	app, _ := newEventAppAs(nil, event)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/events/1/tiers", nil)
	resp, _ := doRequest(t, app, req)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("tier event draft harus 404 untuk publik, dapat %d", resp.StatusCode)
	}
}

func TestListTiersOfDraftEventVisibleToOwner(t *testing.T) {
	event := &model.Event{ID: 1, OrganizerID: 10, Status: model.EventStatusDraft, Version: 1}
	app, _ := newEventAppAs(&middleware.Actor{UserID: 10, Role: model.RoleOrganizer}, event)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/events/1/tiers", nil)
	resp, _ := doRequest(t, app, req)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pemilik harus bisa melihat tier draft, dapat %d", resp.StatusCode)
	}
}

func TestListTiersOfPublishedEventVisibleToPublic(t *testing.T) {
	event := &model.Event{ID: 1, OrganizerID: 10, Status: model.EventStatusPublished, Version: 1}
	app, _ := newEventAppAs(nil, event)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/events/1/tiers", nil)
	resp, _ := doRequest(t, app, req)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("event published harus terbuka untuk publik, dapat %d", resp.StatusCode)
	}
}

func publishedEvent() *model.Event {
	return &model.Event{ID: 1, OrganizerID: 10, Status: model.EventStatusPublished, SaleControl: model.SaleControlEnabled, Version: 1}
}

func TestAdminCanPauseAndCloseAnyEvent(t *testing.T) {
	for _, path := range []string{"pause", "close"} {
		event := publishedEvent()
		app, _ := newEventAppAs(&middleware.Actor{UserID: 1, Role: model.RoleAdmin}, event)

		resp, body := postJSON(t, app, "/api/v1/events/1/"+path, `{}`, nil)
		if resp.StatusCode >= 300 {
			t.Errorf("admin %s event orang lain = %d (%s); want sukses", path, resp.StatusCode, body)
		}
	}
}

func TestOwnerNoLongerOrganizerCannotManageOwnEvent(t *testing.T) {
	event := publishedEvent()
	app, _ := newEventAppAs(&middleware.Actor{UserID: 10, Role: model.RoleAttendee}, event)

	resp, _ := postJSON(t, app, "/api/v1/events/1/pause", `{}`, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("pemilik yang sudah bukan organizer = %d; want 403", resp.StatusCode)
	}
}

func TestOtherOrganizerGets404OnEveryMutation(t *testing.T) {
	for _, path := range []string{"pause", "resume", "close", "publish", "complete"} {
		app, _ := newEventAppAs(&middleware.Actor{UserID: 99, Role: model.RoleOrganizer}, publishedEvent())
		resp, _ := postJSON(t, app, "/api/v1/events/1/"+path, `{}`, nil)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("organizer lain %s = %d; want 404", path, resp.StatusCode)
		}
	}
}

// lifecycleApp memasang event service dengan admin sebagai aktor dan mengembalikan repo untuk diasersi.
func lifecycleApp(event *model.Event, tiers ...*model.TicketTier) (*fiber.App, *fakeEventRepo, *fakeTierRepo) {
	app := fiber.New(fiber.Config{ErrorHandler: helper.ErrorHandler})
	eventRepo := newFakeEventRepo()
	eventRepo.events[event.ID] = event
	tierRepo := newFakeTierRepo()
	for _, t := range tiers {
		tierRepo.tiers[t.ID] = t
	}
	uc := usecase.NewEventUsecase(&noopTxMgr{}, eventRepo, tierRepo, &fakeStaffRepo{}, &fakeAuditRepo{}, &fakeOutboxRepo{})
	app.Use(func(c *fiber.Ctx) error {
		middleware.SetActor(c, middleware.Actor{UserID: 1, Role: model.RoleAdmin})
		return c.Next()
	})
	service.NewEventService(uc, []byte("test-secret-at-least-32-bytes-long!")).Register(app.Group("/api/v1"), passGuards)
	return app, eventRepo, tierRepo
}

func publishApp(event *model.Event, tiers ...*model.TicketTier) *fiber.App {
	app, _, _ := lifecycleApp(event, tiers...)
	return app
}

func draftEvent(saleClose, starts time.Time) *model.Event {
	return &model.Event{
		ID: 1, OrganizerID: 10, Status: model.EventStatusDraft, SaleControl: model.SaleControlEnabled, Version: 1,
		VenueCapacity: 100, SaleOpenAt: saleClose.Add(-time.Hour), SaleCloseAt: saleClose, StartsAt: starts, EndsAt: starts.Add(2 * time.Hour),
	}
}

func publishStatus(t *testing.T, app *fiber.App) (int, string) {
	t.Helper()
	resp, body := postJSON(t, app, "/api/v1/events/1/publish", `{}`, nil)
	return resp.StatusCode, string(body)
}

func TestPublishRejectsSaleCloseTooCloseToEventStart(t *testing.T) {
	now := time.Now().UTC()
	// hold 10 menit + grace 2 menit = 12 menit: penjualan tutup 5 menit sebelum konser tidak memberi waktu checkout
	app := publishApp(draftEvent(now.Add(time.Hour), now.Add(time.Hour+5*time.Minute)), &model.TicketTier{ID: 1, EventID: 1, PriceAmount: 1000, Quota: 10})

	if code, body := publishStatus(t, app); code != http.StatusUnprocessableEntity || !strings.Contains(body, "sale_close_at") {
		t.Errorf("= %d %s; want 422 dengan field sale_close_at", code, body)
	}
}

func TestPublishRejectsSaleWindowAlreadyClosed(t *testing.T) {
	now := time.Now().UTC()
	app := publishApp(draftEvent(now.Add(-time.Minute), now.Add(48*time.Hour)), &model.TicketTier{ID: 1, EventID: 1, PriceAmount: 1000, Quota: 10})

	if code, body := publishStatus(t, app); code != http.StatusUnprocessableEntity || !strings.Contains(body, "sale_close_at") {
		t.Errorf("= %d %s; want 422 dengan field sale_close_at", code, body)
	}
}

func TestPublishRejectsEventWithZeroTotalQuota(t *testing.T) {
	now := time.Now().UTC()
	app := publishApp(draftEvent(now.Add(time.Hour), now.Add(48*time.Hour)), &model.TicketTier{ID: 1, EventID: 1, PriceAmount: 1000, Quota: 0})

	if code, _ := publishStatus(t, app); code != http.StatusUnprocessableEntity {
		t.Errorf("kuota total 0 = %d; want 422", code)
	}
}

func TestPublishAcceptsSellableEventWithRoomForCheckout(t *testing.T) {
	now := time.Now().UTC()
	app := publishApp(draftEvent(now.Add(time.Hour), now.Add(48*time.Hour)), &model.TicketTier{ID: 1, EventID: 1, PriceAmount: 1000, Quota: 10})

	if code, body := publishStatus(t, app); code >= 300 {
		t.Errorf("= %d %s; want sukses", code, body)
	}
}

func TestSaleControlTransitionToCurrentStateIsIdempotent(t *testing.T) {
	event := publishedEvent()
	app, _, _ := lifecycleApp(event)

	for _, step := range []struct {
		path string
		want int
	}{
		{"pause", 200}, {"pause", 200}, // retry setelah timeout tidak boleh 409
		{"resume", 200}, {"resume", 200},
		{"close", 200}, {"close", 200},
		{"resume", 409}, // CLOSED tetap terminal
	} {
		resp, body := postJSON(t, app, "/api/v1/events/1/"+step.path, `{}`, nil)
		if resp.StatusCode != step.want {
			t.Errorf("%s = %d (%s); want %d", step.path, resp.StatusCode, body, step.want)
		}
	}
}

func TestDraftEventMaxTicketsPerUserCanBeCorrected(t *testing.T) {
	app, events, _ := lifecycleApp(draftEvent(time.Now().Add(time.Hour), time.Now().Add(48*time.Hour)))
	events.events[1].MaxTicketsPerUser = 4

	req := httptest.NewRequest(http.MethodPatch, "/api/v1/events/1", strings.NewReader(`{"max_tickets_per_user":6,"version":1}`))
	req.Header.Set("Content-Type", "application/json")
	if resp, body := doRequest(t, app, req); resp.StatusCode != http.StatusOK || events.events[1].MaxTicketsPerUser != 6 {
		t.Errorf("= %d %s max=%d; want 200 dan 6", resp.StatusCode, body, events.events[1].MaxTicketsPerUser)
	}

	req = httptest.NewRequest(http.MethodPatch, "/api/v1/events/1", strings.NewReader(`{"max_tickets_per_user":11,"version":2}`))
	req.Header.Set("Content-Type", "application/json")
	if resp, _ := doRequest(t, app, req); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("max 11 = %d; want 422 (CHECK database 1..10)", resp.StatusCode)
	}
}

func TestDraftEventCanBeArchivedButPublishedCannot(t *testing.T) {
	draft := draftEvent(time.Now().Add(time.Hour), time.Now().Add(48*time.Hour))
	app, _, _ := lifecycleApp(draft)
	if resp, body := postJSON(t, app, "/api/v1/events/1/archive", `{}`, nil); resp.StatusCode != 200 || draft.Status != model.EventStatusArchived || !strings.Contains(string(body), `"status":"ARCHIVED"`) {
		t.Errorf("= %d %s status=%s; want 200 dengan EventDetail berstatus ARCHIVED", resp.StatusCode, body, draft.Status)
	}

	app, _, _ = lifecycleApp(publishedEvent())
	if resp, _ := postJSON(t, app, "/api/v1/events/1/archive", `{}`, nil); resp.StatusCode != http.StatusConflict {
		t.Errorf("arsip event terbit = %d; want 409", resp.StatusCode)
	}
}

func TestDraftTierCanBeDeletedOnlyBeforePublish(t *testing.T) {
	tier := &model.TicketTier{ID: 7, EventID: 1, Code: "TYPO", PriceAmount: 1000, Quota: 5}
	app, _, tiers := lifecycleApp(draftEvent(time.Now().Add(time.Hour), time.Now().Add(48*time.Hour)), tier)

	del := func(id string) int {
		resp, _ := doRequest(t, app, httptest.NewRequest(http.MethodDelete, "/api/v1/tiers/"+id, nil))
		return resp.StatusCode
	}
	if got := del("7"); got != http.StatusNoContent || len(tiers.tiers) != 0 {
		t.Errorf("hapus tier draft = %d sisa=%d; want 204 dan 0", got, len(tiers.tiers))
	}
	if got := del("7"); got != http.StatusNotFound {
		t.Errorf("hapus ulang = %d; want 404", got)
	}

	published := publishedEvent()
	app, _, _ = lifecycleApp(published, &model.TicketTier{ID: 8, EventID: 1, Quota: 5})
	if resp, _ := doRequest(t, app, httptest.NewRequest(http.MethodDelete, "/api/v1/tiers/8", nil)); resp.StatusCode != http.StatusConflict {
		t.Errorf("hapus tier event terbit = %d; want 409", resp.StatusCode)
	}
}

type lockLogEvents struct {
	*fakeEventRepo
	log *[]string
}

func (r lockLogEvents) GetByIDForUpdate(ctx context.Context, tx repository.DBTX, id int64) (*model.Event, error) {
	*r.log = append(*r.log, "event")
	return r.fakeEventRepo.GetByIDForUpdate(ctx, tx, id)
}

type lockLogTiers struct {
	*fakeTierRepo
	log *[]string
}

func (r lockLogTiers) GetByIDForUpdate(ctx context.Context, tx repository.DBTX, id int64) (*model.TicketTier, error) {
	*r.log = append(*r.log, "tier")
	return r.fakeTierRepo.GetByIDForUpdate(ctx, tx, id)
}

// Urutan lock global: event guard sebelum tier. Urutan terbalik bisa deadlock dengan CreateHold dan DeleteTier.
func TestUpdateTierLocksEventBeforeTier(t *testing.T) {
	var order []string
	events, tiers := newFakeEventRepo(), newFakeTierRepo()
	events.events[1] = &model.Event{ID: 1, OrganizerID: 1, Status: model.EventStatusDraft, VenueCapacity: 100, Version: 1}
	tiers.tiers[1] = &model.TicketTier{ID: 1, EventID: 1, Name: "Lama", PriceAmount: 1000, Quota: 10, Version: 1}
	uc := usecase.NewEventUsecase(&noopTxMgr{}, lockLogEvents{events, &order}, lockLogTiers{tiers, &order},
		&fakeStaffRepo{}, &fakeAuditRepo{}, &fakeOutboxRepo{})

	name := "Baru"
	tier, err := uc.UpdateTier(context.Background(), 1, usecase.Actor{ID: 1, Role: model.RoleOrganizer},
		model.UpdateTierRequest{Name: &name, Version: 1}, "req_uji")
	if err != nil || tier.Name != "Baru" {
		t.Fatalf("UpdateTier = %+v, %v", tier, err)
	}
	if strings.Join(order, ",") != "event,tier" {
		t.Errorf("urutan lock = %v; want [event tier]", order)
	}
}

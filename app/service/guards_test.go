package service_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"

	"github.com/viesloxy/ngawimusical-backend/app/model"
	"github.com/viesloxy/ngawimusical-backend/app/service"
	"github.com/viesloxy/ngawimusical-backend/app/usecase"
	"github.com/viesloxy/ngawimusical-backend/helper"
	"github.com/viesloxy/ngawimusical-backend/middleware"
)

// passGuards dipakai tes yang menyuntikkan Actor sendiri dan tidak menguji autentikasi.
var passGuards = middleware.Guards{
	Require:  func(c *fiber.Ctx) error { return c.Next() },
	Optional: func(c *fiber.Ctx) error { return c.Next() },
}

// guardedApp memasang event dan booking dengan penjaga asli dan verifier yang menolak semua token.
func guardedApp() *fiber.App {
	app := fiber.New(fiber.Config{ErrorHandler: helper.ErrorHandler})
	events := newFakeEventRepo()
	events.events[1] = &model.Event{ID: 1, OrganizerID: 10, Status: model.EventStatusPublished, Version: 1}
	secret := []byte("test-secret-at-least-32-bytes-long!")

	ev := usecase.NewEventUsecase(&noopTxMgr{}, events, newFakeTierRepo(), &fakeStaffRepo{}, &fakeAuditRepo{}, &fakeOutboxRepo{})
	bk := usecase.NewBookingUsecase(&noopTxMgr{}, events, newFakeTierRepo(), newFakeBookingRepo(), newFakeUserLimitRepo(),
		newFakeIdempotencyRepo(), &fakeInventoryRepo{}, &fakeOutboxRepo{}, &fakeAuditRepo{}, 10*time.Minute, 2*time.Minute)

	guards := middleware.NewGuards(func(context.Context, string) (middleware.Actor, error) {
		return middleware.Actor{}, middleware.ErrInvalidToken
	})
	api := app.Group("/api/v1")
	service.NewEventService(ev, secret).Register(api, guards)
	service.NewBookingService(bk, secret).Register(api, guards)
	return app
}

// Route tanpa penjaga (fail open) tidak boleh ada: tiap route event dan booking membawa
// minimal dua handler, yaitu penjaga autentikasi lalu handler itu sendiri.
func TestEveryEventAndBookingRouteHasAnAuthGuard(t *testing.T) {
	routes := 0
	for _, r := range guardedApp().GetRoutes() {
		if !strings.HasPrefix(r.Path, "/api/v1/") || r.Method == http.MethodHead {
			continue
		}
		routes++
		if len(r.Handlers) < 2 {
			t.Errorf("%s %s tidak punya penjaga autentikasi", r.Method, r.Path)
		}
	}
	if routes < 14 {
		t.Errorf("hanya %d route diperiksa; daftar route berubah?", routes)
	}
}

func TestPublicCatalogStaysOpenAndMutationsRejectBadToken(t *testing.T) {
	app := guardedApp()
	do := func(method, path, body string) int {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer token-rusak")
		resp, _ := doRequest(t, app, req)
		return resp.StatusCode
	}

	if got := do(http.MethodGet, "/api/v1/events/1", ""); got != http.StatusOK {
		t.Errorf("detail event publik dengan token rusak = %d; want 200 (anonim)", got)
	}
	for _, c := range [][2]string{{http.MethodPost, "/api/v1/events/1/pause"}, {http.MethodPost, "/api/v1/bookings"}, {http.MethodGet, "/api/v1/bookings"}} {
		if got := do(c[0], c[1], `{}`); got != http.StatusUnauthorized {
			t.Errorf("%s %s dengan token rusak = %d; want 401", c[0], c[1], got)
		}
	}
}

func codeOf(t *testing.T, app *fiber.App, method, path, body string, hdr map[string]string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, raw := doRequest(t, app, req)
	return resp.StatusCode, errorCode(t, raw)
}

func TestBusinessConflictsUseSpecificErrorCodes(t *testing.T) {
	// hold pada event yang dijeda
	st := newBookingStack()
	ev := openEventWithTier(st.events, st.tiers)
	ev.SaleControl = model.SaleControlPaused
	code, ec := codeOf(t, st.app, http.MethodPost, "/api/v1/bookings", `{"event_id":"1","tier_id":"1","quantity":1}`,
		map[string]string{"Idempotency-Key": "specific-code-key-0001"})
	if code != 409 || ec != "SALE_NOT_ACTIVE" {
		t.Errorf("hold saat dijeda = %d %s; want 409 SALE_NOT_ACTIVE", code, ec)
	}

	// cancel booking yang bukan HELD
	st = newBookingStack()
	openEventWithTier(st.events, st.tiers)
	st.bookings.bookings[1] = &model.Booking{ID: 1, UserID: 1, EventID: 1, TierID: 1, Quantity: 1, Status: model.BookingStatusConfirmed}
	code, ec = codeOf(t, st.app, http.MethodPost, "/api/v1/bookings/1/cancel", ``, map[string]string{"Idempotency-Key": "specific-code-key-0002"})
	if code != 409 || ec != "BOOKING_NOT_CANCELLABLE" {
		t.Errorf("cancel booking CONFIRMED = %d %s; want 409 BOOKING_NOT_CANCELLABLE", code, ec)
	}

	// publish event yang sudah terbit
	app := publishApp(publishedEvent())
	code, ec = codeOf(t, app, http.MethodPost, "/api/v1/events/1/publish", `{}`, nil)
	if code != 409 || ec != "INVALID_STATE_TRANSITION" {
		t.Errorf("publish ulang = %d %s; want 409 INVALID_STATE_TRANSITION", code, ec)
	}
}

func TestMalformedPathIdAndCursorAreValidationErrorsNotBadJson(t *testing.T) {
	app := guardedApp()
	for _, path := range []string{"/api/v1/events/abc", "/api/v1/events?cursor=%%%tidak-valid"} {
		code, ec := codeOf(t, app, http.MethodGet, path, "", nil)
		if code != 422 || ec != "VALIDATION_FAILED" {
			t.Errorf("%s = %d %s; want 422 VALIDATION_FAILED", path, code, ec)
		}
	}
	st := newBookingStack()
	code, ec := codeOf(t, st.app, http.MethodGet, "/api/v1/bookings/abc", "", nil)
	if code != 422 || ec != "VALIDATION_FAILED" {
		t.Errorf("booking id salah = %d %s; want 422 VALIDATION_FAILED", code, ec)
	}
	// body yang bukan JSON tetap 400 MALFORMED_JSON
	code, ec = codeOf(t, st.app, http.MethodPost, "/api/v1/bookings", `{`, map[string]string{"Idempotency-Key": "specific-code-key-0003"})
	if code != 400 || ec != "MALFORMED_JSON" {
		t.Errorf("body rusak = %d %s; want 400 MALFORMED_JSON", code, ec)
	}
}

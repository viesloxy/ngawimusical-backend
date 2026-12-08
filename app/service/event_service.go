package service

import (
	"github.com/viesloxy/ngawimusical-backend/app/usecase"
	"strconv"

	"github.com/gofiber/fiber/v2"

	"github.com/viesloxy/ngawimusical-backend/app/model"
	"github.com/viesloxy/ngawimusical-backend/helper"
	"github.com/viesloxy/ngawimusical-backend/middleware"
)

// EventService menangani HTTP request/response untuk endpoint event.
type EventService struct {
	uc           *usecase.EventUsecase
	cursorSecret []byte
}

// NewEventService membuat instance baru EventService.
func NewEventService(uc *usecase.EventUsecase, cursorSecret []byte) *EventService {
	return &EventService{uc: uc, cursorSecret: cursorSecret}
}

// Register mendaftarkan seluruh endpoint event ke router Fiber.
// Sesuai dengan kontrak tim (ADR-02), setiap service mengekspor Register.
func (s *EventService) Register(router fiber.Router, g middleware.Guards) {
	events := router.Group("/events")

	// Endpoint publik (pengunjung)
	events.Get("", g.Optional, s.ListPublishedEvents)
	events.Get("/:id", g.Optional, s.GetEvent)
	events.Get("/:id/tiers", g.Optional, s.ListTiers)

	// Endpoint mutasi organizer
	events.Post("", g.Require, s.CreateEvent)
	events.Patch("/:id", g.Require, s.UpdateEvent)
	events.Post("/:id/tiers", g.Require, s.CreateTier)
	events.Post("/:id/publish", g.Require, s.PublishEvent)
	events.Post("/:id/pause", g.Require, s.PauseSale)
	events.Post("/:id/resume", g.Require, s.ResumeSale)
	events.Post("/:id/close", g.Require, s.CloseSale)
	events.Post("/:id/cancel", g.Require, s.CancelEvent)
	events.Post("/:id/complete", g.Require, s.CompleteEvent)
	events.Post("/:id/archive", g.Require, s.ArchiveEvent)

	// Endpoint tier update
	router.Patch("/tiers/:id", g.Require, s.UpdateTier)
	router.Delete("/tiers/:id", g.Require, s.DeleteTier)
}

// CreateEvent menangani POST /api/v1/events.
func (s *EventService) CreateEvent(c *fiber.Ctx) error {
	actor, ok := middleware.GetActor(c)
	if !ok {
		return helper.Unauthenticated()
	}

	if actor.Role != "organizer" && actor.Role != "admin" {
		return helper.Forbidden()
	}

	var req model.CreateEventRequest
	if err := c.BodyParser(&req); err != nil {
		return helper.NewAppError(400, "MALFORMED_JSON", "Format request tidak valid.")
	}

	requestID := helper.RequestID(c)
	event, err := s.uc.CreateEvent(c.UserContext(), actor.UserID, req, requestID)
	if err != nil {
		return err
	}

	return helper.Created(c, event)
}

// GetEvent menangani GET /api/v1/events/:id.
func (s *EventService) GetEvent(c *fiber.Ctx) error {
	eventID, err := strconv.ParseInt(c.Params("id"), 10, 64)
	if err != nil {
		return helper.NewValidationError(map[string]string{"id": "ID event tidak valid."})
	}

	event, err := s.uc.GetEvent(c.UserContext(), eventID)
	if err != nil {
		return err
	}

	if !canViewEvent(c, event) {
		return helper.NotFound()
	}

	return helper.OK(c, event)
}

// canViewEvent: event PUBLISHED boleh dilihat siapa saja; selain itu hanya organizer pemilik atau admin.
func canViewEvent(c *fiber.Ctx, event *model.Event) bool {
	if event.Status == model.EventStatusPublished {
		return true
	}
	actor, ok := middleware.GetActor(c)
	return ok && (actor.UserID == event.OrganizerID || actor.Role == model.RoleAdmin)
}

// ListPublishedEvents menangani GET /api/v1/events.
func (s *EventService) ListPublishedEvents(c *fiber.Ctx) error {
	limit, _ := strconv.Atoi(c.Query("limit", "20"))
	if limit <= 0 || limit > 100 {
		limit = 20
	}

	var cursor *helper.Cursor
	if raw := c.Query("cursor"); raw != "" {
		decoded, err := helper.DecodeCursor(s.cursorSecret, raw)
		if err != nil {
			return helper.NewValidationError(map[string]string{"cursor": "Cursor tidak valid."})
		}
		cursor = &decoded
	}

	events, err := s.uc.ListPublishedEvents(c.UserContext(), cursor, limit)
	if err != nil {
		return err
	}

	responses := make([]model.EventListResponse, len(events))
	for i, e := range events {
		responses[i] = toEventListResponse(e)
	}

	result := fiber.Map{
		"items": responses,
	}

	if len(events) == limit {
		last := events[len(events)-1]
		nextCursor, err := helper.EncodeCursor(s.cursorSecret, helper.Cursor{
			CreatedAt: last.CreatedAt,
			ID:        last.ID,
		})
		if err == nil {
			result["next_cursor"] = nextCursor
		}
	}

	return helper.OK(c, result)
}

// UpdateEvent menangani PATCH /api/v1/events/:id.
func (s *EventService) UpdateEvent(c *fiber.Ctx) error {
	eventID, err := strconv.ParseInt(c.Params("id"), 10, 64)
	if err != nil {
		return helper.NewValidationError(map[string]string{"id": "ID event tidak valid."})
	}

	actor, ok := middleware.GetActor(c)
	if !ok {
		return helper.Unauthenticated()
	}

	var req model.UpdateEventRequest
	if err := c.BodyParser(&req); err != nil {
		return helper.NewAppError(400, "MALFORMED_JSON", "Format request tidak valid.")
	}

	requestID := helper.RequestID(c)
	event, err := s.uc.UpdateEvent(c.UserContext(), eventID, asActor(actor), req, requestID)
	if err != nil {
		return err
	}

	return helper.OK(c, event)
}

// CreateTier menangani POST /api/v1/events/:id/tiers.
func (s *EventService) CreateTier(c *fiber.Ctx) error {
	eventID, err := strconv.ParseInt(c.Params("id"), 10, 64)
	if err != nil {
		return helper.NewValidationError(map[string]string{"id": "ID event tidak valid."})
	}

	actor, ok := middleware.GetActor(c)
	if !ok {
		return helper.Unauthenticated()
	}

	var req model.CreateTierRequest
	if err := c.BodyParser(&req); err != nil {
		return helper.NewAppError(400, "MALFORMED_JSON", "Format request tidak valid.")
	}

	requestID := helper.RequestID(c)
	tier, err := s.uc.CreateTier(c.UserContext(), eventID, asActor(actor), req, requestID)
	if err != nil {
		return err
	}

	return helper.Created(c, tier)
}

// UpdateTier menangani PATCH /api/v1/tiers/:id.
func (s *EventService) UpdateTier(c *fiber.Ctx) error {
	tierID, err := strconv.ParseInt(c.Params("id"), 10, 64)
	if err != nil {
		return helper.NewValidationError(map[string]string{"id": "ID tier tidak valid."})
	}

	actor, ok := middleware.GetActor(c)
	if !ok {
		return helper.Unauthenticated()
	}

	var req model.UpdateTierRequest
	if err := c.BodyParser(&req); err != nil {
		return helper.NewAppError(400, "MALFORMED_JSON", "Format request tidak valid.")
	}

	requestID := helper.RequestID(c)
	tier, err := s.uc.UpdateTier(c.UserContext(), tierID, asActor(actor), req, requestID)
	if err != nil {
		return err
	}

	return helper.OK(c, tier)
}

// ListTiers menangani GET /api/v1/events/:id/tiers.
func (s *EventService) ListTiers(c *fiber.Ctx) error {
	eventID, err := strconv.ParseInt(c.Params("id"), 10, 64)
	if err != nil {
		return helper.NewValidationError(map[string]string{"id": "ID event tidak valid."})
	}

	event, err := s.uc.GetEvent(c.UserContext(), eventID)
	if err != nil {
		return err
	}
	if !canViewEvent(c, event) {
		return helper.NotFound()
	}

	tiers, err := s.uc.ListTiers(c.UserContext(), eventID)
	if err != nil {
		return err
	}

	responses := make([]model.TierResponse, len(tiers))
	for i, t := range tiers {
		responses[i] = toTierResponse(t)
	}

	return helper.OK(c, responses)
}

// PublishEvent menangani POST /api/v1/events/:id/publish.
func (s *EventService) PublishEvent(c *fiber.Ctx) error {
	eventID, err := strconv.ParseInt(c.Params("id"), 10, 64)
	if err != nil {
		return helper.NewValidationError(map[string]string{"id": "ID event tidak valid."})
	}

	actor, ok := middleware.GetActor(c)
	if !ok {
		return helper.Unauthenticated()
	}

	requestID := helper.RequestID(c)
	if err := s.uc.PublishEvent(c.UserContext(), eventID, asActor(actor), requestID); err != nil {
		return err
	}

	return s.respondEvent(c, fiber.StatusOK, eventID)
}

// PauseSale menangani POST /api/v1/events/:id/pause.
func (s *EventService) PauseSale(c *fiber.Ctx) error {
	eventID, err := strconv.ParseInt(c.Params("id"), 10, 64)
	if err != nil {
		return helper.NewValidationError(map[string]string{"id": "ID event tidak valid."})
	}

	actor, ok := middleware.GetActor(c)
	if !ok {
		return helper.Unauthenticated()
	}

	requestID := helper.RequestID(c)
	if err := s.uc.PauseSale(c.UserContext(), eventID, asActor(actor), requestID); err != nil {
		return err
	}

	return s.respondEvent(c, fiber.StatusOK, eventID)
}

// ResumeSale menangani POST /api/v1/events/:id/resume.
func (s *EventService) ResumeSale(c *fiber.Ctx) error {
	eventID, err := strconv.ParseInt(c.Params("id"), 10, 64)
	if err != nil {
		return helper.NewValidationError(map[string]string{"id": "ID event tidak valid."})
	}

	actor, ok := middleware.GetActor(c)
	if !ok {
		return helper.Unauthenticated()
	}

	requestID := helper.RequestID(c)
	if err := s.uc.ResumeSale(c.UserContext(), eventID, asActor(actor), requestID); err != nil {
		return err
	}

	return s.respondEvent(c, fiber.StatusOK, eventID)
}

// CloseSale menangani POST /api/v1/events/:id/close.
func (s *EventService) CloseSale(c *fiber.Ctx) error {
	eventID, err := strconv.ParseInt(c.Params("id"), 10, 64)
	if err != nil {
		return helper.NewValidationError(map[string]string{"id": "ID event tidak valid."})
	}

	actor, ok := middleware.GetActor(c)
	if !ok {
		return helper.Unauthenticated()
	}

	requestID := helper.RequestID(c)
	if err := s.uc.CloseSale(c.UserContext(), eventID, asActor(actor), requestID); err != nil {
		return err
	}

	return s.respondEvent(c, fiber.StatusOK, eventID)
}

// CancelEvent menangani POST /api/v1/events/:id/cancel.
func (s *EventService) CancelEvent(c *fiber.Ctx) error {
	eventID, err := strconv.ParseInt(c.Params("id"), 10, 64)
	if err != nil {
		return helper.NewValidationError(map[string]string{"id": "ID event tidak valid."})
	}

	actor, ok := middleware.GetActor(c)
	if !ok {
		return helper.Unauthenticated()
	}
	if actor.Role != model.RoleOrganizer && actor.Role != model.RoleAdmin {
		return helper.Forbidden()
	}

	var body struct {
		Reason string `json:"reason" validate:"required,min=3,max=500"`
	}
	if err := c.BodyParser(&body); err != nil {
		return helper.NewAppError(400, "MALFORMED_JSON", "Format request tidak valid.")
	}
	if err := helper.Validate(body); err != nil {
		return err
	}

	requestID := helper.RequestID(c)
	if err := s.uc.CancelEvent(c.UserContext(), eventID, asActor(actor), body.Reason, requestID); err != nil {
		return err
	}

	return s.respondEvent(c, fiber.StatusAccepted, eventID)
}

// CompleteEvent menangani POST /api/v1/events/:id/complete.
func (s *EventService) CompleteEvent(c *fiber.Ctx) error {
	eventID, err := strconv.ParseInt(c.Params("id"), 10, 64)
	if err != nil {
		return helper.NewValidationError(map[string]string{"id": "ID event tidak valid."})
	}

	actor, ok := middleware.GetActor(c)
	if !ok {
		return helper.Unauthenticated()
	}

	requestID := helper.RequestID(c)
	if err := s.uc.CompleteEvent(c.UserContext(), eventID, asActor(actor), requestID); err != nil {
		return err
	}

	return s.respondEvent(c, fiber.StatusOK, eventID)
}

// toEventListResponse mengonversi entity Event ke DTO daftar.
func toEventListResponse(e model.Event) model.EventListResponse {
	return model.EventListResponse{
		ID:            e.ID,
		Code:          e.Code,
		Title:         e.Title,
		Venue:         e.Venue,
		VenueCapacity: e.VenueCapacity,
		Status:        e.Status,
		SaleOpenAt:    e.SaleOpenAt,
		SaleCloseAt:   e.SaleCloseAt,
		StartsAt:      e.StartsAt,
		EndsAt:        e.EndsAt,
		CreatedAt:     e.CreatedAt,
	}
}

// toTierResponse mengonversi entity TicketTier ke DTO respons.
func toTierResponse(t model.TicketTier) model.TierResponse {
	available := t.AvailableCount()
	return model.TierResponse{
		ID:             t.ID,
		EventID:        t.EventID,
		Code:           t.Code,
		Name:           t.Name,
		PriceAmount:    t.PriceAmount,
		FeeAmount:      t.FeeAmount,
		Quota:          t.Quota,
		AvailableCount: available,
		Status:         model.TierAvailabilityStatus(available),
		CreatedAt:      t.CreatedAt,
	}
}

// respondEvent membaca ulang event setelah aksi sukses, agar client langsung menerima state terbaru
// (status, sale_control, version) tanpa GET tambahan.
func (s *EventService) respondEvent(c *fiber.Ctx, status int, eventID int64) error {
	event, err := s.uc.GetEvent(c.UserContext(), eventID)
	if err != nil {
		return err
	}
	return helper.JSON(c, status, event)
}

func asActor(a middleware.Actor) usecase.Actor {
	return usecase.Actor{ID: a.UserID, Role: a.Role}
}

// ArchiveEvent menangani POST /api/v1/events/:id/archive.
func (s *EventService) ArchiveEvent(c *fiber.Ctx) error {
	eventID, err := strconv.ParseInt(c.Params("id"), 10, 64)
	if err != nil {
		return helper.NewValidationError(map[string]string{"id": "ID event tidak valid."})
	}
	actor, ok := middleware.GetActor(c)
	if !ok {
		return helper.Unauthenticated()
	}
	if err := s.uc.ArchiveEvent(c.UserContext(), eventID, asActor(actor), helper.RequestID(c)); err != nil {
		return err
	}
	return s.respondEvent(c, fiber.StatusOK, eventID)
}

// DeleteTier menangani DELETE /api/v1/tiers/:id.
func (s *EventService) DeleteTier(c *fiber.Ctx) error {
	tierID, err := strconv.ParseInt(c.Params("id"), 10, 64)
	if err != nil {
		return helper.NewValidationError(map[string]string{"id": "ID tier tidak valid."})
	}
	actor, ok := middleware.GetActor(c)
	if !ok {
		return helper.Unauthenticated()
	}
	if err := s.uc.DeleteTier(c.UserContext(), tierID, asActor(actor), helper.RequestID(c)); err != nil {
		return err
	}
	return helper.NoContent(c)
}

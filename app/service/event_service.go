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
// CreateEvent godoc
//
// @Summary      Membuat draft event
// @Description  Hanya organizer atau admin. Event baru berstatus DRAFT dengan sale control ENABLED.
// @Tags         events
// @Accept       json
// @Produce      json
// @Param        body  body  model.CreateEventRequest  true  "Data event"
// @Success      201   {object}  helper.SuccessResponse{data=model.Event}
// @Failure      400   {object}  helper.ErrorResponse
// @Failure      401   {object}  helper.ErrorResponse
// @Failure      403   {object}  helper.ErrorResponse
// @Failure      422   {object}  helper.ErrorResponse
// @Security     BearerAuth
// @Router       /events [post]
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
// GetEvent godoc
//
// @Summary      Detail event
// @Description  Event PUBLISHED boleh dilihat siapa saja. Status lain hanya untuk pemilik atau admin.
// @Tags         events
// @Produce      json
// @Param        id  path  int  true  "ID event"
// @Success      200  {object}  helper.SuccessResponse{data=model.Event}
// @Failure      404  {object}  helper.ErrorResponse
// @Failure      422  {object}  helper.ErrorResponse  "ID bukan angka"
// @Router       /events/{id} [get]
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
// ListPublishedEvents godoc
//
// @Summary      Daftar event yang sudah dipublikasikan
// @Description  Paginasi memakai cursor bertanda tangan. Kirim next_cursor dari respons sebelumnya.
// @Tags         events
// @Produce      json
// @Param        limit   query  int     false  "Jumlah per halaman, 1 sampai 100"  default(20)
// @Param        cursor  query  string  false  "Cursor halaman berikutnya"
// @Success      200     {object}  helper.SuccessResponse{data=model.EventPage}
// @Failure      422     {object}  helper.ErrorResponse  "Cursor tidak valid"
// @Router       /events [get]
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

	page := model.EventPage{Items: responses}

	if len(events) == limit {
		last := events[len(events)-1]
		nextCursor, err := helper.EncodeCursor(s.cursorSecret, helper.Cursor{
			CreatedAt: last.CreatedAt,
			ID:        last.ID,
		})
		if err == nil {
			page.NextCursor = nextCursor
		}
	}

	return helper.OK(c, page)
}

// UpdateEvent menangani PATCH /api/v1/events/:id.
// UpdateEvent godoc
//
// @Summary      Mengubah draft event
// @Description  Memakai optimistic locking. Kirim version terakhir yang dilihat.
// @Tags         events
// @Accept       json
// @Produce      json
// @Param        id    path  int                      true  "ID event"
// @Param        body  body  model.UpdateEventRequest  true  "Field yang diubah dan version"
// @Success      200   {object}  helper.SuccessResponse{data=model.Event}
// @Failure      401   {object}  helper.ErrorResponse
// @Failure      403   {object}  helper.ErrorResponse
// @Failure      404   {object}  helper.ErrorResponse
// @Failure      409   {object}  helper.ErrorResponse  "VERSION_CONFLICT atau konfigurasi dibekukan"
// @Failure      422   {object}  helper.ErrorResponse
// @Security     BearerAuth
// @Router       /events/{id} [patch]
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
// CreateTier godoc
//
// @Summary      Menambah tier pada draft event
// @Tags         events
// @Accept       json
// @Produce      json
// @Param        id    path  int                     true  "ID event"
// @Param        body  body  model.CreateTierRequest  true  "Data tier"
// @Success      201   {object}  helper.SuccessResponse{data=model.TicketTier}
// @Failure      401   {object}  helper.ErrorResponse
// @Failure      403   {object}  helper.ErrorResponse
// @Failure      404   {object}  helper.ErrorResponse
// @Failure      409   {object}  helper.ErrorResponse  "Kode tier sudah dipakai atau event bukan draft"
// @Failure      422   {object}  helper.ErrorResponse
// @Security     BearerAuth
// @Router       /events/{id}/tiers [post]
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
// UpdateTier godoc
//
// @Summary      Mengubah tier pada draft event
// @Tags         events
// @Accept       json
// @Produce      json
// @Param        id    path  int                     true  "ID tier"
// @Param        body  body  model.UpdateTierRequest  true  "Field yang diubah dan version"
// @Success      200   {object}  helper.SuccessResponse{data=model.TicketTier}
// @Failure      401   {object}  helper.ErrorResponse
// @Failure      403   {object}  helper.ErrorResponse
// @Failure      404   {object}  helper.ErrorResponse
// @Failure      409   {object}  helper.ErrorResponse  "VERSION_CONFLICT atau konfigurasi dibekukan"
// @Failure      422   {object}  helper.ErrorResponse
// @Security     BearerAuth
// @Router       /tiers/{id} [patch]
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
// ListTiers godoc
//
// @Summary      Daftar tier sebuah event
// @Description  Menampilkan harga, kuota, sisa stok, dan status ketersediaan.
// @Tags         events
// @Produce      json
// @Param        id  path  int  true  "ID event"
// @Success      200  {object}  helper.SuccessResponse{data=[]model.TierResponse}
// @Failure      404  {object}  helper.ErrorResponse
// @Failure      422  {object}  helper.ErrorResponse
// @Router       /events/{id}/tiers [get]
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
// PublishEvent godoc
//
// @Summary      Mempublikasikan draft event
// @Description  Event wajib punya minimal satu tier, harga di atas nol, total kuota tidak melebihi kapasitas venue, dan penjualan tutup minimal 12 menit sebelum konser.
// @Tags         events
// @Produce      json
// @Param        id  path  int  true  "ID event"
// @Success      200  {object}  helper.SuccessResponse{data=model.Event}
// @Failure      401  {object}  helper.ErrorResponse
// @Failure      403  {object}  helper.ErrorResponse
// @Failure      404  {object}  helper.ErrorResponse
// @Failure      409  {object}  helper.ErrorResponse  "INVALID_STATE_TRANSITION"
// @Failure      422  {object}  helper.ErrorResponse  "Aturan publish tidak terpenuhi"
// @Security     BearerAuth
// @Router       /events/{id}/publish [post]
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
// PauseSale godoc
//
// @Summary      Menghentikan penjualan sementara
// @Tags         events
// @Produce      json
// @Param        id  path  int  true  "ID event"
// @Success      200  {object}  helper.SuccessResponse{data=model.Event}
// @Failure      401  {object}  helper.ErrorResponse
// @Failure      403  {object}  helper.ErrorResponse
// @Failure      404  {object}  helper.ErrorResponse
// @Failure      409  {object}  helper.ErrorResponse
// @Security     BearerAuth
// @Router       /events/{id}/pause [post]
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
// ResumeSale godoc
//
// @Summary      Melanjutkan penjualan
// @Tags         events
// @Produce      json
// @Param        id  path  int  true  "ID event"
// @Success      200  {object}  helper.SuccessResponse{data=model.Event}
// @Failure      401  {object}  helper.ErrorResponse
// @Failure      403  {object}  helper.ErrorResponse
// @Failure      404  {object}  helper.ErrorResponse
// @Failure      409  {object}  helper.ErrorResponse
// @Security     BearerAuth
// @Router       /events/{id}/resume [post]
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
// CloseSale godoc
//
// @Summary      Menutup penjualan secara permanen
// @Tags         events
// @Produce      json
// @Param        id  path  int  true  "ID event"
// @Success      200  {object}  helper.SuccessResponse{data=model.Event}
// @Failure      401  {object}  helper.ErrorResponse
// @Failure      403  {object}  helper.ErrorResponse
// @Failure      404  {object}  helper.ErrorResponse
// @Failure      409  {object}  helper.ErrorResponse
// @Security     BearerAuth
// @Router       /events/{id}/close [post]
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
// CancelEvent godoc
//
// @Summary      Membatalkan event
// @Description  Hanya organizer pemilik atau admin. Respons 202 karena pembatalan booking diproses menyusul lewat outbox dan scheduler.
// @Tags         events
// @Accept       json
// @Produce      json
// @Param        id    path  int                        true  "ID event"
// @Param        body  body  model.CancelEventRequest    true  "Alasan pembatalan"
// @Success      202   {object}  helper.SuccessResponse{data=model.Event}
// @Failure      400   {object}  helper.ErrorResponse
// @Failure      401   {object}  helper.ErrorResponse
// @Failure      403   {object}  helper.ErrorResponse
// @Failure      404   {object}  helper.ErrorResponse
// @Failure      409   {object}  helper.ErrorResponse  "INVALID_STATE_TRANSITION"
// @Failure      422   {object}  helper.ErrorResponse
// @Security     BearerAuth
// @Router       /events/{id}/cancel [post]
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

	var body model.CancelEventRequest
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
// CompleteEvent godoc
//
// @Summary      Menandai event selesai
// @Description  Hanya boleh setelah ends_at terlewati.
// @Tags         events
// @Produce      json
// @Param        id  path  int  true  "ID event"
// @Success      200  {object}  helper.SuccessResponse{data=model.Event}
// @Failure      401  {object}  helper.ErrorResponse
// @Failure      403  {object}  helper.ErrorResponse
// @Failure      404  {object}  helper.ErrorResponse
// @Failure      409  {object}  helper.ErrorResponse
// @Security     BearerAuth
// @Router       /events/{id}/complete [post]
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
// ArchiveEvent godoc
//
// @Summary      Mengarsipkan draft event
// @Description  Hanya event DRAFT yang bisa diarsipkan.
// @Tags         events
// @Produce      json
// @Param        id  path  int  true  "ID event"
// @Success      200  {object}  helper.SuccessResponse{data=model.Event}
// @Failure      401  {object}  helper.ErrorResponse
// @Failure      403  {object}  helper.ErrorResponse
// @Failure      404  {object}  helper.ErrorResponse
// @Failure      409  {object}  helper.ErrorResponse  "INVALID_STATE_TRANSITION"
// @Security     BearerAuth
// @Router       /events/{id}/archive [post]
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
// DeleteTier godoc
//
// @Summary      Menghapus tier pada draft event
// @Description  Dipakai untuk memperbaiki kode tier yang salah ketik. Event yang sudah published membekukan konfigurasi.
// @Tags         events
// @Produce      json
// @Param        id  path  int  true  "ID tier"
// @Success      204  "Tier dihapus, tanpa body"
// @Failure      401  {object}  helper.ErrorResponse
// @Failure      403  {object}  helper.ErrorResponse
// @Failure      404  {object}  helper.ErrorResponse
// @Failure      409  {object}  helper.ErrorResponse  "EVENT_CONFIGURATION_FROZEN"
// @Failure      422  {object}  helper.ErrorResponse
// @Security     BearerAuth
// @Router       /tiers/{id} [delete]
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

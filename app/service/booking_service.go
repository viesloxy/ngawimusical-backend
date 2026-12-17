package service

import (
	"encoding/json"
	"github.com/viesloxy/ngawimusical-backend/app/usecase"
	"strconv"
	"strings"

	"github.com/gofiber/fiber/v2"

	"github.com/viesloxy/ngawimusical-backend/app/model"
	"github.com/viesloxy/ngawimusical-backend/helper"
	"github.com/viesloxy/ngawimusical-backend/middleware"
)

// BookingService menangani HTTP request/response untuk endpoint booking.
type BookingService struct {
	uc           *usecase.BookingUsecase
	cursorSecret []byte
}

// NewBookingService membuat instance baru BookingService.
func NewBookingService(uc *usecase.BookingUsecase, cursorSecret []byte) *BookingService {
	return &BookingService{uc: uc, cursorSecret: cursorSecret}
}

// Register mendaftarkan seluruh endpoint booking ke router Fiber.
// Sesuai dengan kontrak tim (ADR-02), setiap service mengekspor Register.
func (s *BookingService) Register(router fiber.Router, g middleware.Guards) {
	bookings := router.Group("/bookings")

	// Endpoint reservasi hold & manajemen booking attendee
	bookings.Post("", g.Require, s.CreateHold)
	bookings.Get("", g.Require, s.ListBookings)
	bookings.Get("/:id", g.Require, s.GetBooking)
	bookings.Post("/:id/cancel", g.Require, s.CancelHold)
}

// CreateHold menangani POST /api/v1/bookings.
// CreateHold godoc
//
// @Summary      Membuat hold tiket
// @Description  Mengurangi stok secara atomik dengan conditional update. Idempotency-Key wajib 16 sampai 128 karakter.
// @Description  Kode error 409: SOLD_OUT, USER_LIMIT_EXCEEDED, ACTIVE_HOLD_EXISTS, IDEMPOTENCY_KEY_REUSED, OPERATION_IN_PROGRESS, SALE_NOT_ACTIVE.
// @Tags         bookings
// @Accept       json
// @Produce      json
// @Param        Idempotency-Key  header  string                     true  "Kunci idempotensi, 16 sampai 128 karakter"
// @Param        body             body    model.CreateBookingRequest  true  "Event, tier, dan jumlah tiket"
// @Success      201              {object}  helper.SuccessResponse{data=model.BookingResponse}
// @Failure      401              {object}  helper.ErrorResponse
// @Failure      404              {object}  helper.ErrorResponse
// @Failure      409              {object}  helper.ErrorResponse  "Stok habis, batas akun, atau konflik status"
// @Failure      422              {object}  helper.ErrorResponse  "Validasi atau Idempotency-Key tidak valid"
// @Failure      503              {object}  helper.ErrorResponse  "SYSTEM_BUSY, boleh diulang"
// @Security     BearerAuth
// @Router       /bookings [post]
func (s *BookingService) CreateHold(c *fiber.Ctx) error {
	actor, ok := middleware.GetActor(c)
	if !ok {
		return helper.Unauthenticated()
	}

	idempotencyKey, err := idempotencyKey(c)
	if err != nil {
		return err
	}

	var req model.CreateBookingRequest
	bodyBytes := c.Body()
	if err := json.Unmarshal(bodyBytes, &req); err != nil {
		return helper.NewAppError(400, "MALFORMED_JSON", "Format request JSON tidak valid.")
	}

	if err := helper.Validate(req); err != nil {
		return err
	}

	eventID, tierID := req.EventID, req.TierID

	requestID := helper.RequestID(c)

	// Kanonisasi payload untuk idempotency hash
	canonicalPayload, _ := json.Marshal(map[string]any{
		"event_id": eventID,
		"tier_id":  tierID,
		"quantity": req.Quantity,
	})

	internalReq := usecase.CreateHoldRequestInternal{
		UserID:         actor.UserID,
		EventID:        eventID,
		TierID:         tierID,
		Quantity:       req.Quantity,
		IdempotencyKey: idempotencyKey,
		RequestID:      requestID,
		PayloadBytes:   canonicalPayload,
	}

	resp, err := s.uc.CreateHold(c.UserContext(), internalReq)
	if err != nil {
		return err
	}

	return helper.Created(c, resp)
}

// GetBooking menangani GET /api/v1/bookings/:id.
// GetBooking godoc
//
// @Summary      Detail booking milik sendiri
// @Description  Booking milik pengguna lain dijawab 404 agar keberadaannya tidak bocor.
// @Tags         bookings
// @Produce      json
// @Param        id  path  int  true  "ID booking"
// @Success      200  {object}  helper.SuccessResponse{data=model.BookingResponse}
// @Failure      401  {object}  helper.ErrorResponse
// @Failure      404  {object}  helper.ErrorResponse
// @Failure      422  {object}  helper.ErrorResponse
// @Security     BearerAuth
// @Router       /bookings/{id} [get]
func (s *BookingService) GetBooking(c *fiber.Ctx) error {
	actor, ok := middleware.GetActor(c)
	if !ok {
		return helper.Unauthenticated()
	}

	bookingID, err := strconv.ParseInt(c.Params("id"), 10, 64)
	if err != nil {
		return helper.NewValidationError(map[string]string{"id": "ID booking tidak valid."})
	}

	resp, err := s.uc.GetBooking(c.UserContext(), bookingID, actor.UserID, actor.Role)
	if err != nil {
		return err
	}

	return helper.OK(c, resp)
}

// ListBookings menangani GET /api/v1/bookings.
// ListBookings godoc
//
// @Summary      Daftar booking milik pengguna yang login
// @Description  Paginasi cursor. Kirim next_cursor dari respons sebelumnya.
// @Tags         bookings
// @Produce      json
// @Param        limit   query  int     false  "Jumlah per halaman, 1 sampai 100"  default(20)
// @Param        cursor  query  string  false  "Cursor halaman berikutnya"
// @Success      200     {object}  helper.SuccessResponse{data=model.BookingPage}
// @Failure      401     {object}  helper.ErrorResponse
// @Failure      422     {object}  helper.ErrorResponse
// @Security     BearerAuth
// @Router       /bookings [get]
func (s *BookingService) ListBookings(c *fiber.Ctx) error {
	actor, ok := middleware.GetActor(c)
	if !ok {
		return helper.Unauthenticated()
	}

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

	bookings, err := s.uc.ListUserBookings(c.UserContext(), actor.UserID, cursor, limit)
	if err != nil {
		return err
	}

	page := model.BookingPage{Items: bookings}

	if len(bookings) == limit {
		last := bookings[len(bookings)-1]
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

// CancelHold menangani POST /api/v1/bookings/:id/cancel.
// CancelHold godoc
//
// @Summary      Membatalkan hold
// @Description  Idempotency-Key wajib. Key yang sama mengembalikan hasil yang sama. Key baru pada booking yang sudah batal menghasilkan 409.
// @Tags         bookings
// @Produce      json
// @Param        id               path    int     true  "ID booking"
// @Param        Idempotency-Key  header  string  true  "Kunci idempotensi, 16 sampai 128 karakter"
// @Success      200              {object}  helper.SuccessResponse{data=model.BookingResponse}
// @Failure      401              {object}  helper.ErrorResponse
// @Failure      404              {object}  helper.ErrorResponse
// @Failure      409              {object}  helper.ErrorResponse  "BOOKING_NOT_CANCELLABLE atau konflik idempotensi"
// @Failure      422              {object}  helper.ErrorResponse
// @Security     BearerAuth
// @Router       /bookings/{id}/cancel [post]
func (s *BookingService) CancelHold(c *fiber.Ctx) error {
	actor, ok := middleware.GetActor(c)
	if !ok {
		return helper.Unauthenticated()
	}

	bookingID, err := strconv.ParseInt(c.Params("id"), 10, 64)
	if err != nil {
		return helper.NewValidationError(map[string]string{"id": "ID booking tidak valid."})
	}

	idempotencyKey, err := idempotencyKey(c)
	if err != nil {
		return err
	}

	requestID := helper.RequestID(c)
	if err := s.uc.CancelHold(c.UserContext(), bookingID, actor.UserID, idempotencyKey, requestID); err != nil {
		return err
	}

	// Booking dibaca ulang agar client menerima status terbaru, baik pada request pertama maupun replay.
	booking, err := s.uc.GetBooking(c.UserContext(), bookingID, actor.UserID, actor.Role)
	if err != nil {
		return err
	}
	return helper.OK(c, booking)
}

// idempotencyKey membaca header Idempotency-Key (wajib, 16 sampai 128 karakter).
func idempotencyKey(c *fiber.Ctx) (string, error) {
	key := strings.TrimSpace(c.Get("Idempotency-Key"))
	if key == "" {
		return "", helper.NewValidationError(map[string]string{
			"idempotency_key": "Header Idempotency-Key wajib disertakan.",
		})
	}
	if len(key) < 16 || len(key) > 128 {
		return "", helper.NewValidationError(map[string]string{
			"idempotency_key": "Panjang Idempotency-Key harus antara 16 dan 128 karakter.",
		})
	}
	return key, nil
}

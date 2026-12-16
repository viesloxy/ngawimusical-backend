package usecase

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/viesloxy/ngawimusical-backend/app/model"
	"github.com/viesloxy/ngawimusical-backend/app/repository"
	"github.com/viesloxy/ngawimusical-backend/helper"
)

// BookingUsecase menangani logika bisnis reservasi hold tiket dan pembatalan.
type BookingUsecase struct {
	txMgr           repository.TxManager
	eventRepo       repository.EventRepository
	tierRepo        repository.TicketTierRepository
	bookingRepo     repository.BookingRepository
	userLimitRepo   repository.UserEventLimitRepository
	idempotencyRepo repository.IdempotencyRepository
	inventoryRepo   repository.InventoryMovementRepository
	outboxRepo      repository.OutboxRepository
	auditRepo       repository.AuditLogRepository
	holdTTL         time.Duration
	releaseGrace    time.Duration
}

// NewBookingUsecase membuat instance baru BookingUsecase.
func NewBookingUsecase(
	txMgr repository.TxManager,
	eventRepo repository.EventRepository,
	tierRepo repository.TicketTierRepository,
	bookingRepo repository.BookingRepository,
	userLimitRepo repository.UserEventLimitRepository,
	idempotencyRepo repository.IdempotencyRepository,
	inventoryRepo repository.InventoryMovementRepository,
	outboxRepo repository.OutboxRepository,
	auditRepo repository.AuditLogRepository,
	holdTTL time.Duration,
	releaseGrace time.Duration,
) *BookingUsecase {
	if holdTTL <= 0 {
		holdTTL = 10 * time.Minute
	}
	if releaseGrace <= 0 {
		releaseGrace = 2 * time.Minute
	}
	return &BookingUsecase{
		txMgr:           txMgr,
		eventRepo:       eventRepo,
		tierRepo:        tierRepo,
		bookingRepo:     bookingRepo,
		userLimitRepo:   userLimitRepo,
		idempotencyRepo: idempotencyRepo,
		inventoryRepo:   inventoryRepo,
		outboxRepo:      outboxRepo,
		auditRepo:       auditRepo,
		holdTTL:         holdTTL,
		releaseGrace:    releaseGrace,
	}
}

// CreateHoldRequestInternal parameter usecase untuk create hold.
type CreateHoldRequestInternal struct {
	UserID         int64
	EventID        int64
	TierID         int64
	Quantity       int
	IdempotencyKey string
	RequestID      string
	PayloadBytes   []byte
}

// CreateHold melakukan reservasi tiket sementara (status HELD).
// Menerapkan protokol lock global dan conditional update atomik.
func (uc *BookingUsecase) CreateHold(ctx context.Context, req CreateHoldRequestInternal) (*model.BookingResponse, error) {
	if req.Quantity < 1 || req.Quantity > 4 {
		return nil, helper.NewValidationError(map[string]string{"quantity": "Quantity harus antara 1 dan 4."})
	}
	if req.IdempotencyKey == "" {
		return nil, helper.NewValidationError(map[string]string{"idempotency_key": "Idempotency-Key wajib disertakan."})
	}

	requestHash := repository.HashPayload(req.PayloadBytes)
	retentionUntil := time.Now().UTC().Add(30 * 24 * time.Hour)

	var result *model.BookingResponse

	err := uc.txMgr.WithTx(ctx, func(ctx context.Context, tx repository.DBTX) error {
		// 1. Event Guard (FOR SHARE)
		event, err := uc.eventRepo.GetByIDForShare(ctx, tx, req.EventID)
		if err != nil {
			if errors.Is(err, repository.ErrNotFound) {
				return helper.NotFound()
			}
			return fmt.Errorf("ambil event guard: %w", err)
		}

		// 2. Idempotency Record (INSERT ON CONFLICT / SELECT FOR UPDATE)
		idemRecord := &model.IdempotencyRecord{
			UserID:         req.UserID,
			OperationScope: fmt.Sprintf("booking:create:%d", req.EventID),
			IdempotencyKey: req.IdempotencyKey,
			RequestHash:    requestHash,
			RetentionUntil: retentionUntil,
		}

		existingIdem, isNew, err := uc.idempotencyRepo.InsertOrGet(ctx, tx, idemRecord)
		if err != nil {
			if errors.Is(err, repository.ErrIdempotencyKeyReused) {
				return helper.Conflict("IDEMPOTENCY_KEY_REUSED", "Idempotency-Key sudah dipakai dengan request berbeda.")
			}
			if errors.Is(err, repository.ErrOperationInProgress) {
				return helper.Conflict("OPERATION_IN_PROGRESS", "Operasi dengan Idempotency-Key ini sedang berlangsung.")
			}
			return fmt.Errorf("idempotency check: %w", err)
		}

		// Replay jika sudah selesai
		if !isNew && existingIdem.IsCompleted() {
			var resp model.BookingResponse
			if err := json.Unmarshal(existingIdem.ResponseBody, &resp); err != nil {
				return fmt.Errorf("unmarshal replayed response: %w", err)
			}
			result = &resp
			return nil
		}

		// Replay sudah ditangani di atas; state penjualan baru diperiksa untuk operasi baru.
		now := time.Now().UTC()
		if !event.IsSaleActive(now) {
			return helper.Conflict("SALE_NOT_ACTIVE", "Penjualan tiket untuk event ini sedang tidak aktif.")
		}

		// 3. User Event Limit (Baris stabil FOR UPDATE)
		userLimit, err := uc.userLimitRepo.UpsertAndLock(ctx, tx, req.EventID, req.UserID, event.MaxTicketsPerUser)
		if err != nil {
			return fmt.Errorf("lock user event limit: %w", err)
		}

		// Cek apakah user sudah punya hold aktif (1 hold aktif per user per event).
		// Diperiksa sebelum batas akun karena hold aktif ikut memakan batas itu.
		activeBooking, err := uc.bookingRepo.FindActiveByUserAndEvent(ctx, tx, req.UserID, req.EventID)
		if err != nil && !errors.Is(err, repository.ErrNotFound) {
			return fmt.Errorf("cek active booking: %w", err)
		}
		if activeBooking != nil {
			return helper.Conflict("ACTIVE_HOLD_EXISTS", "Anda masih memiliki reservasi aktif yang belum diselesaikan.")
		}

		if userLimit.RemainingCapacity() < req.Quantity {
			return helper.Conflict("USER_LIMIT_EXCEEDED", "Jumlah tiket melebihi batas akun untuk konser ini.")
		}

		// 4. Booking Record (Persiapkan ID dan Kode Booking)
		bookingCode, err := generateBookingCode()
		if err != nil {
			return fmt.Errorf("generate booking code: %w", err)
		}

		// 5. Tier Stock Conditional Update (Atomik: quota - held - sold - retired >= quantity)
		tier, err := uc.tierRepo.HoldStock(ctx, tx, req.TierID, req.EventID, req.Quantity)
		if err != nil {
			if errors.Is(err, repository.ErrSoldOut) {
				return helper.Conflict("SOLD_OUT", "Tiket untuk kategori ini sudah habis.")
			}
			if errors.Is(err, repository.ErrNotFound) {
				return helper.NotFound()
			}
			return fmt.Errorf("hold tier stock: %w", err)
		}

		// Tambahkan held pada user limit
		if err := uc.userLimitRepo.AddHeld(ctx, tx, req.EventID, req.UserID, req.Quantity); err != nil {
			if errors.Is(err, repository.ErrUserLimitExceeded) {
				return helper.Conflict("USER_LIMIT_EXCEEDED", "Jumlah tiket melebihi batas akun untuk konser ini.")
			}
			return fmt.Errorf("update user limit held: %w", err)
		}

		// 6. Simpan Booking HELD
		expiresAt := now.Add(uc.holdTTL)
		releaseAt := expiresAt.Add(uc.releaseGrace)
		totalAmount := model.CalculateTotal(tier.PriceAmount, tier.FeeAmount, req.Quantity)

		booking := &model.Booking{
			BookingCode:     bookingCode,
			UserID:          req.UserID,
			EventID:         req.EventID,
			TierID:          req.TierID,
			Quantity:        req.Quantity,
			Status:          model.BookingStatusHeld,
			UnitPriceAmount: tier.PriceAmount,
			UnitFeeAmount:   tier.FeeAmount,
			TotalAmount:     totalAmount,
			Currency:        "IDR",
			ExpiresAt:       expiresAt,
			ReleaseAt:       releaseAt,
			SwapCount:       0,
			Version:         1,
		}

		if err := uc.bookingRepo.Create(ctx, tx, booking); err != nil {
			if errors.Is(err, repository.ErrActiveHoldExists) {
				return helper.Conflict("ACTIVE_HOLD_EXISTS", "Anda masih memiliki reservasi aktif yang belum diselesaikan.")
			}
			return fmt.Errorf("create booking: %w", err)
		}

		// 7. Inventory Movement Ledger
		movement := &model.InventoryMovement{
			OperationID:  operationID(idemRecord.OperationScope, req.UserID, req.IdempotencyKey),
			TierID:       req.TierID,
			BookingID:    booking.ID,
			MovementType: model.MovementHold,
			DeltaHeld:    req.Quantity,
			DeltaSold:    0,
			DeltaRetired: 0,
			Reason:       fmt.Sprintf("Hold booking %s", booking.BookingCode),
		}
		if err := uc.inventoryRepo.Create(ctx, tx, movement); err != nil {
			return fmt.Errorf("catat ledger: %w", err)
		}

		// 8. Outbox Event (BookingHeld)
		payloadMap := map[string]any{
			"booking_id":   booking.ID,
			"booking_code": booking.BookingCode,
			"user_id":      booking.UserID,
			"event_id":     booking.EventID,
			"tier_id":      booking.TierID,
			"quantity":     booking.Quantity,
			"total_amount": booking.TotalAmount,
			"expires_at":   booking.ExpiresAt,
			"release_at":   booking.ReleaseAt,
		}
		payloadJSON, _ := json.Marshal(payloadMap)

		outbox := &model.Outbox{
			ID:               uuid.NewString(),
			AggregateID:      fmt.Sprintf("booking:%d", booking.ID),
			AggregateVersion: booking.Version,
			EventType:        model.OutboxEventBookingHeld,
			SchemaVersion:    1,
			Payload:          payloadJSON,
		}
		if err := uc.outboxRepo.Create(ctx, tx, outbox); err != nil {
			return fmt.Errorf("catat outbox: %w", err)
		}

		// 9. Audit Log
		audit := &model.AuditLog{
			ActorID:      &req.UserID,
			Action:       "booking.hold",
			ResourceType: "booking",
			ResourceID:   fmt.Sprintf("%d", booking.ID),
			RequestID:    req.RequestID,
		}
		if err := uc.auditRepo.Create(ctx, tx, audit); err != nil {
			return fmt.Errorf("catat audit: %w", err)
		}

		// 10. Complete Idempotency Record
		respDTO := model.ToBookingResponse(*booking)
		respBytes, _ := json.Marshal(respDTO)

		if err := uc.idempotencyRepo.Complete(ctx, tx, req.UserID, idemRecord.OperationScope, req.IdempotencyKey,
			201, respBytes, fmt.Sprintf("%d", booking.ID)); err != nil {
			return fmt.Errorf("complete idempotency: %w", err)
		}

		result = &respDTO
		return nil
	})

	if err != nil {
		return nil, err
	}

	return result, nil
}

// CancelHold membatalkan booking HELD sebelum payment attempt dibuat.
// Idempotency-Key wajib; retry dengan key dan booking yang sama mengembalikan hasil lama.
// Urutan lock mengikuti kontrak: event guard, idempotency, user limit, booking, tier.
func (uc *BookingUsecase) CancelHold(ctx context.Context, bookingID int64, userID int64, idempotencyKey string, requestID string) error {
	if idempotencyKey == "" {
		return helper.NewValidationError(map[string]string{"idempotency_key": "Idempotency-Key wajib disertakan."})
	}
	payload, _ := json.Marshal(map[string]any{"booking_id": bookingID})

	return uc.txMgr.WithTx(ctx, func(ctx context.Context, tx repository.DBTX) error {
		// Baca tanpa lock hanya untuk mengetahui event dan pemilik; keputusan diambil setelah lock.
		peek, err := uc.bookingRepo.GetByID(ctx, tx, bookingID)
		if err != nil {
			if errors.Is(err, repository.ErrNotFound) {
				return helper.NotFound()
			}
			return fmt.Errorf("ambil booking: %w", err)
		}
		if peek.UserID != userID {
			return helper.NotFound()
		}

		// 1. Event guard
		if _, err := uc.eventRepo.GetByIDForShare(ctx, tx, peek.EventID); err != nil {
			if errors.Is(err, repository.ErrNotFound) {
				return helper.NotFound()
			}
			return fmt.Errorf("ambil event guard: %w", err)
		}

		// 2. Idempotency record
		idem := &model.IdempotencyRecord{
			UserID:         userID,
			OperationScope: fmt.Sprintf("booking:cancel:%d", bookingID),
			IdempotencyKey: idempotencyKey,
			RequestHash:    repository.HashPayload(payload),
			RetentionUntil: time.Now().UTC().Add(30 * 24 * time.Hour),
		}
		existing, isNew, err := uc.idempotencyRepo.InsertOrGet(ctx, tx, idem)
		if err != nil {
			if errors.Is(err, repository.ErrIdempotencyKeyReused) {
				return helper.Conflict("IDEMPOTENCY_KEY_REUSED", "Idempotency-Key sudah dipakai dengan request berbeda.")
			}
			if errors.Is(err, repository.ErrOperationInProgress) {
				return helper.Conflict("OPERATION_IN_PROGRESS", "Operasi dengan Idempotency-Key ini sedang berlangsung.")
			}
			return fmt.Errorf("idempotency check: %w", err)
		}
		if !isNew && existing.IsCompleted() {
			return nil
		}

		// 3. User event limit
		if _, err := uc.userLimitRepo.UpsertAndLock(ctx, tx, peek.EventID, userID, 1); err != nil {
			return fmt.Errorf("lock user event limit: %w", err)
		}

		// 4. Booking FOR UPDATE, validasi ulang setelah lock
		booking, err := uc.bookingRepo.GetByIDForUpdate(ctx, tx, bookingID)
		if err != nil {
			if errors.Is(err, repository.ErrNotFound) {
				return helper.NotFound()
			}
			return fmt.Errorf("ambil booking: %w", err)
		}
		if booking.UserID != userID {
			return helper.NotFound()
		}
		if !booking.CanCancel() {
			return helper.Conflict("BOOKING_NOT_CANCELLABLE", "Hanya booking HELD yang bisa dibatalkan.")
		}

		// 5. Tier
		if err := uc.tierRepo.ReleaseHeldStock(ctx, tx, booking.TierID, booking.Quantity); err != nil {
			return fmt.Errorf("lepas stok tier: %w", err)
		}
		if err := uc.userLimitRepo.SubtractHeld(ctx, tx, booking.EventID, booking.UserID, booking.Quantity); err != nil {
			return fmt.Errorf("kurangi user limit held: %w", err)
		}

		booking.Status = model.BookingStatusCancelled
		booking.Version++
		if err := uc.bookingRepo.Update(ctx, tx, booking); err != nil {
			return fmt.Errorf("update status booking: %w", err)
		}

		movement := &model.InventoryMovement{
			OperationID:  operationID(idem.OperationScope, userID, idempotencyKey),
			TierID:       booking.TierID,
			BookingID:    booking.ID,
			MovementType: model.MovementReleaseCancel,
			DeltaHeld:    -booking.Quantity,
			Reason:       fmt.Sprintf("Cancel booking %s oleh attendee", booking.BookingCode),
		}
		if err := uc.inventoryRepo.Create(ctx, tx, movement); err != nil {
			return fmt.Errorf("catat ledger: %w", err)
		}

		payloadJSON, _ := json.Marshal(map[string]any{
			"booking_id":   booking.ID,
			"booking_code": booking.BookingCode,
			"user_id":      booking.UserID,
			"event_id":     booking.EventID,
		})
		outbox := &model.Outbox{
			ID:               uuid.NewString(),
			AggregateID:      fmt.Sprintf("booking:%d", booking.ID),
			AggregateVersion: booking.Version,
			EventType:        model.OutboxEventBookingCancelled,
			SchemaVersion:    1,
			Payload:          payloadJSON,
		}
		if err := uc.outboxRepo.Create(ctx, tx, outbox); err != nil {
			return fmt.Errorf("catat outbox: %w", err)
		}

		audit := &model.AuditLog{
			ActorID:      &userID,
			Action:       "booking.cancel",
			ResourceType: "booking",
			ResourceID:   fmt.Sprintf("%d", booking.ID),
			RequestID:    requestID,
		}
		if err := uc.auditRepo.Create(ctx, tx, audit); err != nil {
			return fmt.Errorf("catat audit: %w", err)
		}

		return uc.idempotencyRepo.Complete(ctx, tx, userID, idem.OperationScope, idempotencyKey,
			200, []byte("{}"), fmt.Sprintf("%d", booking.ID))
	})
}

// ExpireDue melepaskan hold yang sudah melewati release_at dan mengembalikan jumlah booking yang di-expire.
// Daftar kandidat dibaca tanpa lock. Tiap booking diproses dalam transaksinya sendiri dengan urutan
// lock kontrak (event guard, user limit, booking, tier), dan keputusan jatuh tempo memakai jam database.
// Pemindaian ganda aman: booking yang sudah diproses tidak lagi aktif sehingga dilewati.
func (uc *BookingUsecase) ExpireDue(ctx context.Context, limit int) (int, error) {
	candidates, err := uc.bookingRepo.ListDueRelease(ctx, nil, time.Now().UTC(), limit)
	if err != nil {
		return 0, fmt.Errorf("list booking jatuh tempo: %w", err)
	}
	return uc.releaseAll(ctx, candidates, releaseSpec{
		lock:     uc.bookingRepo.GetDueForUpdate,
		status:   model.BookingStatusExpired,
		movement: model.MovementReleaseExpire,
		outbox:   model.OutboxEventBookingExpired,
		action:   "booking.expire",
		opPrefix: "expire",
		reason:   "kedaluwarsa",
	})
}

// ReleaseHoldsOfCancelledEvents membatalkan hold aktif milik event yang sudah CANCELLED dan melepas stoknya.
// Pembatalan event hanya mengubah status event (cepat), jadi pelepasan booking dikerjakan di sini per booking.
func (uc *BookingUsecase) ReleaseHoldsOfCancelledEvents(ctx context.Context, limit int) (int, error) {
	candidates, err := uc.bookingRepo.ListActiveOfCancelledEvents(ctx, nil, limit)
	if err != nil {
		return 0, fmt.Errorf("list hold event batal: %w", err)
	}
	return uc.releaseAll(ctx, candidates, releaseSpec{
		lock: func(ctx context.Context, tx repository.DBTX, id int64) (*model.Booking, error) {
			b, err := uc.bookingRepo.GetByIDForUpdate(ctx, tx, id)
			if err != nil {
				return nil, err
			}
			if !b.IsActive() {
				return nil, repository.ErrNotFound // sudah diproses
			}
			return b, nil
		},
		status:   model.BookingStatusCancelled,
		movement: model.MovementReleaseCancel,
		outbox:   model.OutboxEventBookingCancelled,
		action:   "booking.cancel_by_event",
		opPrefix: "event-cancel",
		reason:   "dibatalkan karena event dibatalkan",
	})
}

// releaseSpec membedakan jalur pelepasan hold: kriteria kunci, status akhir, dan catatan efek sampingnya.
type releaseSpec struct {
	// lock mengunci booking dan memvalidasi ulang kelayakannya; ErrNotFound berarti tidak ada yang dikerjakan.
	lock     func(ctx context.Context, tx repository.DBTX, id int64) (*model.Booking, error)
	status   string
	movement string
	outbox   string
	action   string
	opPrefix string
	reason   string
}

func (uc *BookingUsecase) releaseAll(ctx context.Context, candidates []model.Booking, spec releaseSpec) (int, error) {
	var errs []error
	released := 0
	for _, c := range candidates {
		done, err := uc.releaseOne(ctx, c, spec)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s booking %d: %w", spec.action, c.ID, err))
			continue
		}
		if done {
			released++
		}
	}
	return released, errors.Join(errs...)
}

func (uc *BookingUsecase) releaseOne(ctx context.Context, c model.Booking, spec releaseSpec) (bool, error) {
	done := false
	err := uc.txMgr.WithTx(ctx, func(ctx context.Context, tx repository.DBTX) error {
		done = false

		// 1. Event guard
		if _, err := uc.eventRepo.GetByIDForShare(ctx, tx, c.EventID); err != nil {
			return fmt.Errorf("ambil event guard: %w", err)
		}
		// 3. User event limit
		if _, err := uc.userLimitRepo.UpsertAndLock(ctx, tx, c.EventID, c.UserID, 1); err != nil {
			return fmt.Errorf("lock user event limit: %w", err)
		}
		// 4. Booking, divalidasi ulang setelah lock
		booking, err := spec.lock(ctx, tx, c.ID)
		if errors.Is(err, repository.ErrNotFound) {
			return nil // sudah diproses atau tidak lagi memenuhi syarat
		}
		if err != nil {
			return fmt.Errorf("ambil booking: %w", err)
		}
		// 6. Tier
		if err := uc.tierRepo.ReleaseHeldStock(ctx, tx, booking.TierID, booking.Quantity); err != nil {
			return fmt.Errorf("lepas stok tier: %w", err)
		}
		if err := uc.userLimitRepo.SubtractHeld(ctx, tx, booking.EventID, booking.UserID, booking.Quantity); err != nil {
			return fmt.Errorf("kurangi user limit held: %w", err)
		}

		booking.Status = spec.status
		booking.Version++
		if err := uc.bookingRepo.Update(ctx, tx, booking); err != nil {
			return fmt.Errorf("update status booking: %w", err)
		}

		if err := uc.inventoryRepo.Create(ctx, tx, &model.InventoryMovement{
			OperationID:  fmt.Sprintf("%s:%d", spec.opPrefix, booking.ID),
			TierID:       booking.TierID,
			BookingID:    booking.ID,
			MovementType: spec.movement,
			DeltaHeld:    -booking.Quantity,
			Reason:       fmt.Sprintf("Hold booking %s %s", booking.BookingCode, spec.reason),
		}); err != nil {
			return fmt.Errorf("catat ledger: %w", err)
		}

		payload, _ := json.Marshal(map[string]any{
			"booking_id":   booking.ID,
			"booking_code": booking.BookingCode,
			"user_id":      booking.UserID,
			"event_id":     booking.EventID,
		})
		if err := uc.outboxRepo.Create(ctx, tx, &model.Outbox{
			ID:               uuid.NewString(),
			AggregateID:      fmt.Sprintf("booking:%d", booking.ID),
			AggregateVersion: booking.Version,
			EventType:        spec.outbox,
			SchemaVersion:    1,
			Payload:          payload,
		}); err != nil {
			return fmt.Errorf("catat outbox: %w", err)
		}

		if err := uc.auditRepo.Create(ctx, tx, &model.AuditLog{
			Action:       spec.action,
			ResourceType: "booking",
			ResourceID:   fmt.Sprintf("%d", booking.ID),
			RequestID:    "scheduler",
		}); err != nil {
			return fmt.Errorf("catat audit: %w", err)
		}

		done = true
		return nil
	})
	return done, err
}

// GetBooking mengambil detail booking dengan verifikasi kepemilikan.
func (uc *BookingUsecase) GetBooking(ctx context.Context, bookingID int64, userID int64, role string) (*model.BookingResponse, error) {
	booking, err := uc.bookingRepo.GetByID(ctx, nil, bookingID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, helper.NotFound()
		}
		return nil, fmt.Errorf("get booking: %w", err)
	}

	if booking.UserID != userID && role != "admin" {
		return nil, helper.NotFound()
	}

	resp := model.ToBookingResponse(*booking)
	return &resp, nil
}

// ListUserBookings mengambil daftar booking milik user.
func (uc *BookingUsecase) ListUserBookings(ctx context.Context, userID int64, cursor *helper.Cursor, limit int) ([]model.BookingResponse, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	bookings, err := uc.bookingRepo.ListByUserID(ctx, nil, userID, cursor, limit)
	if err != nil {
		return nil, fmt.Errorf("list bookings: %w", err)
	}

	responses := make([]model.BookingResponse, len(bookings))
	for i, b := range bookings {
		responses[i] = model.ToBookingResponse(b)
	}
	return responses, nil
}

// operationID adalah identitas operasi pada ledger. Key idempotensi hanya unik per user,
// jadi user dan scope ikut dimasukkan agar dua user dengan key sama tidak bertabrakan.
// Hasilnya di-hash agar selalu muat di VARCHAR(128) walaupun key sepanjang 128 karakter.
func operationID(scope string, userID int64, key string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s:%d:%s", scope, userID, key)))
	return "op_" + hex.EncodeToString(sum[:])
}

func generateBookingCode() (string, error) {
	bytes := make([]byte, 8)
	if _, err := rand.Read(bytes); err != nil {
		return "", err
	}
	return "bkg_" + hex.EncodeToString(bytes), nil
}

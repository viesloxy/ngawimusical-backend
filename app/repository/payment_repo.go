package repository

import (
	"context"
	"time"

	"github.com/viesloxy/ngawimusical-backend/app/model"
)

// Berkas ini berisi kontrak akses data pembayaran, refund, tiket, dan check-in.
// Implementasinya ditambahkan saat modul pembayaran dibangun.

// PaymentAttemptRepository menyediakan akses data untuk payment attempt.
type PaymentAttemptRepository interface {
	Create(ctx context.Context, tx DBTX, attempt *model.PaymentAttempt) error
	GetByID(ctx context.Context, tx DBTX, id int64) (*model.PaymentAttempt, error)
	GetByBookingID(ctx context.Context, tx DBTX, bookingID int64) (*model.PaymentAttempt, error)
	GetByMerchantOrderID(ctx context.Context, tx DBTX, orderID string) (*model.PaymentAttempt, error)
	Update(ctx context.Context, tx DBTX, attempt *model.PaymentAttempt) error
	ListPendingReconciliation(ctx context.Context, tx DBTX, limit int) ([]model.PaymentAttempt, error)
}

// PaymentInboxRepository menyediakan akses data untuk payment webhook inbox.
type PaymentInboxRepository interface {
	Upsert(ctx context.Context, tx DBTX, inbox *model.PaymentInbox) (bool, error)
	ClaimBatch(ctx context.Context, tx DBTX, leaseUntil time.Time, limit int) ([]model.PaymentInbox, error)
	MarkDone(ctx context.Context, tx DBTX, id int64) error
	MarkFailed(ctx context.Context, tx DBTX, id int64, err string, retryAt time.Time) error
}

// RefundRepository menyediakan akses data untuk refund.
type RefundRepository interface {
	Create(ctx context.Context, tx DBTX, refund *model.Refund) error
	GetByID(ctx context.Context, tx DBTX, id int64) (*model.Refund, error)
	GetByCaseKey(ctx context.Context, tx DBTX, caseKey string) (*model.Refund, error)
	Update(ctx context.Context, tx DBTX, refund *model.Refund) error
	ListPending(ctx context.Context, tx DBTX, limit int) ([]model.Refund, error)
}

// TicketRepository menyediakan akses data untuk tiket.
type TicketRepository interface {
	CreateBatch(ctx context.Context, tx DBTX, tickets []model.Ticket) error
	GetByTokenHash(ctx context.Context, tx DBTX, tokenHash string) (*model.Ticket, error)
	GetByIDForUpdate(ctx context.Context, tx DBTX, id int64) (*model.Ticket, error)
	ListByBookingID(ctx context.Context, tx DBTX, bookingID int64) ([]model.Ticket, error)
	UpdateStatus(ctx context.Context, tx DBTX, id int64, status string) error
	CheckIn(ctx context.Context, tx DBTX, id int64) (bool, error)
	VoidByBookingID(ctx context.Context, tx DBTX, bookingID int64) (int, error)
}

// CheckInRepository menyediakan akses data untuk check-in.
type CheckInRepository interface {
	Create(ctx context.Context, tx DBTX, checkIn *model.CheckIn) error
	GetByTicketID(ctx context.Context, tx DBTX, ticketID int64) (*model.CheckIn, error)
}

// OperationalExceptionRepository menyediakan akses data untuk kasus operasional.
type OperationalExceptionRepository interface {
	Create(ctx context.Context, tx DBTX, exception *model.OperationalException) error
	GetByCaseKey(ctx context.Context, tx DBTX, caseKey string) (*model.OperationalException, error)
	Update(ctx context.Context, tx DBTX, exception *model.OperationalException) error
}

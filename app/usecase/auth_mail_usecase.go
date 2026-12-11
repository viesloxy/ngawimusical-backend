package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/viesloxy/ngawimusical-backend/app/model"
	"github.com/viesloxy/ngawimusical-backend/app/repository"
	"github.com/viesloxy/ngawimusical-backend/helper"
)

// authMailConsumer adalah nama consumer pada consumer_receipts.
const authMailConsumer = "auth-mail"

// ErrDeliveryPermanent menandakan email tidak akan pernah bisa dikirim; worker tidak perlu mencoba ulang.
var ErrDeliveryPermanent = errors.New("email tidak bisa dikirim")

// ErrDeliveryBusy menandakan delivery masih disewa proses lain; coba lagi setelah lease habis.
var ErrDeliveryBusy = errors.New("email sedang dikirim proses lain")

type authMailTemplate struct {
	subject string
	body    string // %s pertama token, %s kedua batas waktu
}

var authMailTemplates = map[string]authMailTemplate{
	model.OutboxEventEmailVerificationRequested: {
		subject: "Verifikasi email akun NgawiMusical",
		body: "Halo,\n\nPakai token berikut untuk memverifikasi email akun NgawiMusical kamu:\n\n%s\n\n" +
			"Kirim token ini ke POST /api/v1/auth/verify-email. Token berlaku sampai %s UTC dan hanya bisa dipakai sekali.\n\n" +
			"Abaikan email ini bila kamu tidak memintanya.\n",
	},
	model.OutboxEventPasswordResetRequested: {
		subject: "Reset password akun NgawiMusical",
		body: "Halo,\n\nAda permintaan reset password untuk akun NgawiMusical kamu. Pakai token berikut:\n\n%s\n\n" +
			"Kirim token ini bersama password baru ke POST /api/v1/auth/password/reset. Token berlaku sampai %s UTC dan hanya bisa dipakai sekali.\n\n" +
			"Abaikan email ini bila kamu tidak meminta reset password. Password lama tetap berlaku.\n",
	},
}

func (t authMailTemplate) render(token string, expiresAt time.Time) string {
	return fmt.Sprintf(t.body, token, expiresAt.UTC().Format("02 Jan 2006 15:04"))
}

// AuthMailUsecase mengirim email verifikasi dan reset password dari event outbox.
// Klaim delivery dan penandaan hasil masing-masing transaksi singkat; SMTP dipanggil di luar transaksi.
type AuthMailUsecase struct {
	tx     repository.TxManager
	repo   repository.NotificationRepository
	mailer model.NotificationProvider
	keys   map[string][]byte
	lease  time.Duration
}

// NewAuthMailUsecase menyiapkan usecase. keys berisi key dekripsi token per kid (lihat AuthUsecase.WithMailOutbox).
func NewAuthMailUsecase(tx repository.TxManager, repo repository.NotificationRepository, mailer model.NotificationProvider, keys map[string][]byte, lease time.Duration) *AuthMailUsecase {
	return &AuthMailUsecase{tx: tx, repo: repo, mailer: mailer, keys: keys, lease: lease}
}

// Deliver mengirim satu email untuk event outbox. Aman dipanggil ulang untuk event yang sama:
// delivery yang sudah SENT atau FAILED_PERMANENT tidak dikirim lagi.
// Crash setelah SMTP menerima email dan sebelum SENT tercatat tetap bisa membuat email terkirim dua kali.
func (u *AuthMailUsecase) Deliver(ctx context.Context, eventID, eventType string, raw []byte) error {
	tpl, ok := authMailTemplates[eventType]
	if !ok {
		return fmt.Errorf("%w: tipe event %q tidak dikenal", ErrDeliveryPermanent, eventType)
	}
	var p model.AuthEmailPayload
	if err := json.Unmarshal(raw, &p); err != nil || p.UserID == 0 || p.Email == "" || p.SealedToken == "" {
		return fmt.Errorf("%w: payload event %s tidak valid", ErrDeliveryPermanent, eventID)
	}

	d := model.NotificationDelivery{
		EventID:     eventID,
		UserID:      p.UserID,
		Channel:     "EMAIL",
		Recipient:   p.Email,
		Subject:     tpl.subject,
		Body:        tpl.render("[token disembunyikan]", p.ExpiresAt), // salinan audit tanpa token mentah
		ProviderKey: authMailConsumer + ":" + eventID,
	}
	var claimed bool
	if err := u.tx.WithTx(ctx, func(ctx context.Context, db repository.DBTX) error {
		var err error
		if claimed, err = u.repo.ClaimDelivery(ctx, db, &d, u.lease); err != nil || claimed || !deliveryFinal(d.State) {
			return err
		}
		return u.repo.CreateReceipt(ctx, db, authMailConsumer, eventID)
	}); err != nil {
		return err
	}
	if !claimed {
		if deliveryFinal(d.State) {
			return nil
		}
		return ErrDeliveryBusy
	}

	token, err := helper.OpenTicketToken(u.keys, p.SealedToken)
	if err != nil {
		return u.finish(ctx, d, model.DeliveryStateFailedPermanent, nil,
			fmt.Errorf("%w: token event %s tidak bisa dibuka", ErrDeliveryPermanent, eventID))
	}
	if !time.Now().Before(p.ExpiresAt) {
		return u.finish(ctx, d, model.DeliveryStateFailedPermanent, nil,
			fmt.Errorf("%w: token event %s sudah kedaluwarsa", ErrDeliveryPermanent, eventID))
	}

	msgID, err := u.mailer.SendEmail(d.ProviderKey, d.Recipient, d.Subject, tpl.render(token, p.ExpiresAt))
	if err != nil {
		// Server SMTP bisa saja sudah menerima email sebelum error terjadi, jadi statusnya UNKNOWN, bukan gagal.
		return u.finish(ctx, d, model.DeliveryStateUnknown, nil, fmt.Errorf("kirim email: %w", err))
	}
	return u.finish(ctx, d, model.DeliveryStateSent, &msgID, nil)
}

// finish mencatat hasil percobaan. State final ikut menulis receipt dalam transaksi yang sama.
// Context dilepas dari pembatalan agar email yang sudah terkirim tetap tercatat saat worker dimatikan.
func (u *AuthMailUsecase) finish(ctx context.Context, d model.NotificationDelivery, state string, msgID *string, result error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	err := u.tx.WithTx(ctx, func(ctx context.Context, db repository.DBTX) error {
		if err := u.repo.FinishDelivery(ctx, db, d.ID, state, msgID); err != nil {
			return err
		}
		if !deliveryFinal(state) {
			return nil
		}
		return u.repo.CreateReceipt(ctx, db, authMailConsumer, d.EventID)
	})
	return errors.Join(result, err)
}

func deliveryFinal(state string) bool {
	return state == model.DeliveryStateSent || state == model.DeliveryStateFailedPermanent
}

package usecase_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/viesloxy/ngawimusical-backend/app/model"
	"github.com/viesloxy/ngawimusical-backend/app/repository"
	"github.com/viesloxy/ngawimusical-backend/app/repository/testfake"
	"github.com/viesloxy/ngawimusical-backend/app/usecase"
	"github.com/viesloxy/ngawimusical-backend/helper"
)

var testMailKey = []byte("0123456789abcdef0123456789abcdef")

// memOutbox menyimpan event outbox di memori.
type memOutbox struct{ events []model.Outbox }

func (m *memOutbox) Create(_ context.Context, _ repository.DBTX, o *model.Outbox) error {
	m.events = append(m.events, *o)
	return nil
}
func (*memOutbox) ClaimBatch(context.Context, repository.DBTX, string, time.Duration, int) ([]model.Outbox, error) {
	return nil, nil
}
func (*memOutbox) MarkPublished(context.Context, repository.DBTX, string, string) error { return nil }
func (*memOutbox) MarkFailed(context.Context, repository.DBTX, string, string, string, time.Duration) error {
	return nil
}

// memNotifications meniru aturan klaim repository: satu baris per event, sewa hanya bila PENDING/UNKNOWN dan bebas.
type memNotifications struct {
	row      *model.NotificationDelivery
	leased   bool
	receipts int
}

func (m *memNotifications) ClaimDelivery(_ context.Context, _ repository.DBTX, d *model.NotificationDelivery, _ time.Duration) (bool, error) {
	if m.row == nil {
		row := *d
		row.ID, row.State = 1, model.DeliveryStatePending
		m.row = &row
	}
	claimable := (m.row.State == model.DeliveryStatePending || m.row.State == model.DeliveryStateUnknown) && !m.leased
	if claimable {
		m.row.Attempts++
		m.leased = true
	}
	*d = *m.row
	return claimable, nil
}

func (m *memNotifications) FinishDelivery(_ context.Context, _ repository.DBTX, _ int64, state string, _ *string) error {
	m.row.State, m.leased = state, false
	return nil
}

func (m *memNotifications) CreateReceipt(context.Context, repository.DBTX, string, string) error {
	m.receipts++
	return nil
}

type fakeMailer struct {
	sent []string // body
	fail error
}

func (f *fakeMailer) SendEmail(_, _, _, body string) (string, error) {
	if f.fail != nil {
		return "", f.fail
	}
	f.sent = append(f.sent, body)
	return "<msg@uji>", nil
}

func mailPayload(t *testing.T, token string, expiresAt time.Time) []byte {
	t.Helper()
	sealed, err := helper.SealTicketToken("mail1", testMailKey, token)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(model.AuthEmailPayload{UserID: 7, Email: "a@example.com", SealedToken: sealed, ExpiresAt: expiresAt})
	return raw
}

func newMailUsecase(repo *memNotifications, mailer *fakeMailer) *usecase.AuthMailUsecase {
	return usecase.NewAuthMailUsecase(testfake.Tx{}, repo, mailer, map[string][]byte{"mail1": testMailKey}, time.Minute)
}

func TestDeliverSendsTokenOnceAndKeepsItOutOfTheStoredBody(t *testing.T) {
	repo, mailer := &memNotifications{}, &fakeMailer{}
	uc := newMailUsecase(repo, mailer)
	payload := mailPayload(t, "token-rahasia", time.Now().Add(time.Hour))

	for i := 0; i < 2; i++ {
		if err := uc.Deliver(context.Background(), "ev-1", model.OutboxEventPasswordResetRequested, payload); err != nil {
			t.Fatalf("deliver #%d: %v", i+1, err)
		}
	}
	if len(mailer.sent) != 1 || !strings.Contains(mailer.sent[0], "token-rahasia") {
		t.Fatalf("email terkirim=%d; want tepat 1 berisi token", len(mailer.sent))
	}
	if strings.Contains(repo.row.Body, "token-rahasia") {
		t.Error("body di notification_deliveries tidak boleh memuat token mentah")
	}
	if repo.row.State != model.DeliveryStateSent || repo.receipts != 2 {
		t.Errorf("state=%s receipts=%d; want SENT dan receipt ditulis lagi saat replay", repo.row.State, repo.receipts)
	}
}

func TestDeliverMarksUnknownOnSendErrorAndRetriesLater(t *testing.T) {
	repo, mailer := &memNotifications{}, &fakeMailer{fail: errors.New("smtp mati")}
	uc := newMailUsecase(repo, mailer)
	payload := mailPayload(t, "tok", time.Now().Add(time.Hour))

	err := uc.Deliver(context.Background(), "ev-2", model.OutboxEventEmailVerificationRequested, payload)
	if err == nil || errors.Is(err, usecase.ErrDeliveryPermanent) || repo.row.State != model.DeliveryStateUnknown {
		t.Fatalf("err=%v state=%s; want error sementara dan state UNKNOWN", err, repo.row.State)
	}

	mailer.fail = nil
	if err := uc.Deliver(context.Background(), "ev-2", model.OutboxEventEmailVerificationRequested, payload); err != nil {
		t.Fatalf("percobaan ulang: %v", err)
	}
	if len(mailer.sent) != 1 || repo.row.State != model.DeliveryStateSent || repo.row.Attempts != 2 {
		t.Errorf("sent=%d state=%s attempts=%d; want 1 terkirim, SENT, 2 percobaan", len(mailer.sent), repo.row.State, repo.row.Attempts)
	}
}

func TestDeliverDoesNotSendExpiredOrUnreadableTokens(t *testing.T) {
	cases := map[string][]byte{
		"kedaluwarsa":   mailPayload(t, "tok", time.Now().Add(-time.Minute)),
		"key tidak ada": []byte(`{"user_id":7,"email":"a@example.com","sealed_token":"lain:AAAA","expires_at":"2999-01-01T00:00:00Z"}`),
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			repo, mailer := &memNotifications{}, &fakeMailer{}
			err := newMailUsecase(repo, mailer).Deliver(context.Background(), "ev-3", model.OutboxEventEmailVerificationRequested, payload)
			if !errors.Is(err, usecase.ErrDeliveryPermanent) || len(mailer.sent) != 0 {
				t.Fatalf("err=%v sent=%d; want ErrDeliveryPermanent tanpa kirim", err, len(mailer.sent))
			}
			if repo.row.State != model.DeliveryStateFailedPermanent || repo.receipts != 1 {
				t.Errorf("state=%s receipts=%d; want FAILED_PERMANENT dengan receipt", repo.row.State, repo.receipts)
			}
		})
	}
}

func TestDeliverReturnsBusyWhileAnotherWorkerHoldsTheLease(t *testing.T) {
	repo, mailer := &memNotifications{}, &fakeMailer{}
	payload := mailPayload(t, "tok", time.Now().Add(time.Hour))
	d := model.NotificationDelivery{EventID: "ev-4"}
	_, _ = repo.ClaimDelivery(context.Background(), nil, &d, time.Minute) // worker lain menyewa lebih dulu

	err := newMailUsecase(repo, mailer).Deliver(context.Background(), "ev-4", model.OutboxEventEmailVerificationRequested, payload)
	if !errors.Is(err, usecase.ErrDeliveryBusy) || len(mailer.sent) != 0 {
		t.Fatalf("err=%v sent=%d; want ErrDeliveryBusy tanpa kirim", err, len(mailer.sent))
	}
}

func TestPasswordResetWritesOutboxEventWithSealedToken(t *testing.T) {
	users := testfake.NewUserRepo()
	uc := newTestUsecase(t, users)
	outbox := &memOutbox{}
	uc.WithMailOutbox(outbox, "mail1", testMailKey)

	if err := uc.Register(context.Background(), model.RegisterRequest{Username: "arsalan", Email: "a@example.com", Password: "rahasia123"}); err != nil {
		t.Fatalf("register: %v", err)
	}
	raw, err := uc.RequestPasswordReset(context.Background(), "a@example.com")
	if err != nil || raw == "" {
		t.Fatalf("reset: raw=%q err=%v", raw, err)
	}
	if len(outbox.events) != 1 || outbox.events[0].EventType != model.OutboxEventPasswordResetRequested {
		t.Fatalf("outbox=%+v; want satu PasswordResetRequested", outbox.events)
	}
	if strings.Contains(string(outbox.events[0].Payload), raw) {
		t.Fatal("payload outbox tidak boleh memuat token mentah")
	}
	var p model.AuthEmailPayload
	if err := json.Unmarshal(outbox.events[0].Payload, &p); err != nil {
		t.Fatal(err)
	}
	opened, err := helper.OpenTicketToken(map[string][]byte{"mail1": testMailKey}, p.SealedToken)
	if err != nil || opened != raw || p.Email != "a@example.com" {
		t.Errorf("token terbuka=%q email=%s err=%v; want token sama dengan yang dibuat", opened, p.Email, err)
	}

	// Email tidak terdaftar: tidak ada event, sehingga tidak ada email yang bisa dipakai menebak akun.
	if _, err := uc.RequestPasswordReset(context.Background(), "tidak-ada@example.com"); err != nil || len(outbox.events) != 1 {
		t.Errorf("email tak terdaftar: err=%v events=%d; want tanpa event baru", err, len(outbox.events))
	}
}

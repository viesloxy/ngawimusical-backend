package repository_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/viesloxy/ngawimusical-backend/app/model"
	"github.com/viesloxy/ngawimusical-backend/app/repository"
)

func TestClaimDeliveryLeasesOnceAndStopsAfterFinalState(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()
	user := createTestUser(t, repository.NewUserRepository(), pool)
	repo := repository.NewNotificationRepository()

	eventID := uuid.NewString()
	if err := repository.NewPostgresOutboxRepository(pool).Create(ctx, pool, &model.Outbox{
		ID: eventID, AggregateID: "user:uji", AggregateVersion: 1,
		EventType: model.OutboxEventPasswordResetRequested, SchemaVersion: 1, Payload: []byte(`{}`),
	}); err != nil {
		t.Fatalf("buat outbox: %v", err)
	}
	t.Cleanup(func() { // berjalan sebelum user dihapus; delivery dulu karena FK ke outbox RESTRICT
		_, _ = pool.Exec(context.Background(), `DELETE FROM notification_deliveries WHERE event_id = $1`, eventID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM outbox WHERE id = $1`, eventID)
	})

	newDelivery := func() *model.NotificationDelivery {
		return &model.NotificationDelivery{
			EventID: eventID, UserID: user.ID, Channel: "EMAIL", Recipient: user.Email,
			Subject: "uji", Body: "uji", ProviderKey: "auth-mail:" + eventID,
		}
	}

	first := newDelivery()
	claimed, err := repo.ClaimDelivery(ctx, pool, first, time.Minute)
	if err != nil || !claimed || first.ID == 0 || first.Attempts != 1 {
		t.Fatalf("klaim pertama: claimed=%v id=%d attempts=%d err=%v; want tersewa", claimed, first.ID, first.Attempts, err)
	}

	second := newDelivery()
	claimed, err = repo.ClaimDelivery(ctx, pool, second, time.Minute)
	if err != nil || claimed || second.ID != first.ID || second.State != model.DeliveryStatePending {
		t.Fatalf("klaim saat lease aktif: claimed=%v id=%d state=%s err=%v; want tidak tersewa, baris sama", claimed, second.ID, second.State, err)
	}

	// UNKNOWN melepas lease sehingga percobaan berikutnya bisa mengambil alih.
	if err := repo.FinishDelivery(ctx, pool, first.ID, model.DeliveryStateUnknown, nil); err != nil {
		t.Fatalf("tandai UNKNOWN: %v", err)
	}
	retry := newDelivery()
	if claimed, err = repo.ClaimDelivery(ctx, pool, retry, time.Minute); err != nil || !claimed || retry.Attempts != 2 {
		t.Fatalf("klaim ulang UNKNOWN: claimed=%v attempts=%d err=%v; want tersewa, attempts 2", claimed, retry.Attempts, err)
	}

	msgID := "<pesan@uji>"
	if err := repo.FinishDelivery(ctx, pool, first.ID, model.DeliveryStateSent, &msgID); err != nil {
		t.Fatalf("tandai SENT: %v", err)
	}
	if err := repo.CreateReceipt(ctx, pool, "auth-mail", eventID); err != nil {
		t.Fatalf("receipt: %v", err)
	}
	if err := repo.CreateReceipt(ctx, pool, "auth-mail", eventID); err != nil {
		t.Fatalf("receipt ulang harus aman: %v", err)
	}

	done := newDelivery()
	if claimed, err = repo.ClaimDelivery(ctx, pool, done, time.Minute); err != nil || claimed || done.State != model.DeliveryStateSent {
		t.Fatalf("klaim setelah SENT: claimed=%v state=%s err=%v; want tidak tersewa, SENT", claimed, done.State, err)
	}
}

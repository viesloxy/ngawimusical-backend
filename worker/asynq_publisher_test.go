package worker

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hibiken/asynq"

	"github.com/viesloxy/ngawimusical-backend/app/model"
	"github.com/viesloxy/ngawimusical-backend/config"
	"github.com/viesloxy/ngawimusical-backend/database"
)

func TestAsynqPublisherIsIdempotentPerEventID(t *testing.T) {
	cfg, err := config.Load()
	if err != nil {
		t.Skipf("konfigurasi tidak tersedia: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rc, err := database.NewQueueRedis(ctx, cfg.Redis)
	if err != nil {
		t.Skipf("redis queue tidak tersedia: %v", err)
	}
	defer rc.Close()

	queue := "uji-" + uuid.NewString()[:8]
	insp := asynq.NewInspectorFromRedisClient(rc)
	t.Cleanup(func() { _ = insp.DeleteQueue(queue, true) })

	pub := NewAsynqPublisher(rc, queue, nil)
	ev := model.Outbox{ID: uuid.NewString(), AggregateID: "booking:1", AggregateVersion: 1, EventType: "BookingHeld", SchemaVersion: 1, Payload: []byte(`{"a":1}`)}

	for i := 0; i < 2; i++ {
		if err := pub.Publish(ctx, ev); err != nil {
			t.Fatalf("publish #%d: %v", i+1, err)
		}
	}
	info, err := insp.GetQueueInfo(queue)
	if err != nil || info.Pending != 1 {
		t.Errorf("pending=%v err=%v; want tepat 1 task untuk event yang sama", info, err)
	}
}

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"

	"github.com/viesloxy/ngawimusical-backend/app/model"
)

// AsynqPublisher menaruh event outbox ke antrean Asynq. TaskID = ID event, sehingga pengiriman ulang
// oleh relay (crash setelah enqueue) tidak menggandakan task yang masih aktif. Consumer tetap wajib idempoten
// lewat consumer_receipts karena deduplikasi Asynq punya masa hidup terbatas.
type AsynqPublisher struct {
	client *asynq.Client
	queue  string
	routes map[string]string
}

// NewAsynqPublisher menaruh event ke queue bawaan, kecuali tipe event yang punya rute sendiri di routes.
func NewAsynqPublisher(rc redis.UniversalClient, queue string, routes map[string]string) *AsynqPublisher {
	return &AsynqPublisher{client: asynq.NewClientFromRedisClient(rc), queue: queue, routes: routes}
}

func (p *AsynqPublisher) Publish(ctx context.Context, ev model.Outbox) error {
	body, err := json.Marshal(map[string]any{
		"event_id":          ev.ID,
		"aggregate_id":      ev.AggregateID,
		"aggregate_version": ev.AggregateVersion,
		"schema_version":    ev.SchemaVersion,
		"payload":           json.RawMessage(ev.Payload),
	})
	if err != nil {
		return fmt.Errorf("susun task: %w", err)
	}
	queue, ok := p.routes[ev.EventType]
	if !ok {
		queue = p.queue
	}
	_, err = p.client.EnqueueContext(ctx, asynq.NewTask("outbox:"+ev.EventType, body),
		asynq.TaskID(ev.ID), asynq.Queue(queue), asynq.MaxRetry(10))
	if errors.Is(err, asynq.ErrTaskIDConflict) {
		return nil // sudah ada di antrean: pengiriman ulang yang aman
	}
	return err
}

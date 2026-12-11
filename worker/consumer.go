package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"
)

// DeliverFunc memproses satu event outbox dari antrean. Dipasang dari main.go agar package worker tidak bergantung pada usecase.
type DeliverFunc func(ctx context.Context, eventID, eventType string, payload []byte) error

// outboxTask adalah bentuk body task yang ditulis AsynqPublisher.
type outboxTask struct {
	EventID string          `json:"event_id"`
	Payload json.RawMessage `json:"payload"`
}

// RunConsumer menjalankan server Asynq untuk satu queue sampai ctx selesai.
// handlers dikunci per tipe event outbox. Error yang permanent(err) bernilai true tidak dicoba ulang
// dan langsung masuk arsip Asynq, sehingga tetap terlihat lewat inspector.
func RunConsumer(ctx context.Context, logger *slog.Logger, rc redis.UniversalClient, queue string, concurrency int,
	handlers map[string]DeliverFunc, permanent func(error) bool) error {
	mux := asynq.NewServeMux()
	for eventType, handle := range handlers {
		mux.HandleFunc("outbox:"+eventType, func(ctx context.Context, t *asynq.Task) error {
			var body outboxTask
			if err := json.Unmarshal(t.Payload(), &body); err != nil {
				return fmt.Errorf("body task tidak valid: %v: %w", err, asynq.SkipRetry)
			}
			err := handle(ctx, body.EventID, strings.TrimPrefix(t.Type(), "outbox:"), body.Payload)
			if err != nil && permanent(err) {
				logger.Error("event gagal permanen", "event_id", body.EventID, "type", eventType, "error", err)
				return fmt.Errorf("%w: %w", err, asynq.SkipRetry)
			}
			return err
		})
	}

	srv := asynq.NewServerFromRedisClient(rc, asynq.Config{
		Concurrency: concurrency,
		Queues:      map[string]int{queue: 1},
	})
	if err := srv.Start(mux); err != nil {
		return fmt.Errorf("mulai consumer %s: %w", queue, err)
	}
	logger.Info("consumer berjalan", "queue", queue, "concurrency", concurrency)
	<-ctx.Done()
	srv.Shutdown()
	logger.Info("consumer berhenti", "queue", queue)
	return nil
}

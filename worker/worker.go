package worker

import (
	"context"
	"log/slog"
	"time"

	"github.com/viesloxy/ngawimusical-backend/config"
)

// RelayFunc menjalankan satu putaran relay outbox dan mengembalikan ringkasan untuk log.
type RelayFunc func(ctx context.Context) (string, error)

// Run menjalankan relay outbox. Processor pembayaran, refund, dan notifikasi belum ada.
func Run(ctx context.Context, logger *slog.Logger, cfg config.WorkerConfig, relay RelayFunc) error {
	logger.Info("worker berjalan", "outbox_relay_interval", cfg.OutboxRelayInterval)

	ticker := time.NewTicker(cfg.OutboxRelayInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			logger.Info("worker berhenti")
			return nil
		case <-ticker.C:
			summary, err := relay(ctx)
			if err != nil {
				logger.Error("relay outbox gagal sebagian", "error", err, "hasil", summary)
			} else if summary != "" {
				logger.Info("relay outbox", "hasil", summary)
			}
		}
	}
}

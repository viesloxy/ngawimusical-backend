package worker

import (
	"context"
	"log/slog"
	"time"

	"github.com/viesloxy/ngawimusical-backend/config"
)

// expiryBatch adalah jumlah maksimum booking yang di-expire dalam satu putaran.
const expiryBatch = 100

// ExpireFunc melepaskan hold yang jatuh tempo dan mengembalikan jumlah yang diproses.
// Dipasang dari main.go agar package worker tidak bergantung pada usecase.
type ExpireFunc func(ctx context.Context, limit int) (int, error)

// PurgeFunc membersihkan data kedaluwarsa dan mengembalikan ringkasan untuk log.
type PurgeFunc func(ctx context.Context) (string, error)

const purgeInterval = time.Hour

// RunScheduler menjalankan pemindai expiry hold dan pembersihan data kedaluwarsa. Rekonsiliasi pembayaran belum ada.
func RunScheduler(ctx context.Context, logger *slog.Logger, cfg config.WorkerConfig, expire ExpireFunc, purge PurgeFunc) error {
	logger.Info("scheduler berjalan", "expiry_scan_interval", cfg.ExpiryScanInterval)

	ticker := time.NewTicker(cfg.ExpiryScanInterval)
	defer ticker.Stop()
	purgeTicker := time.NewTicker(purgeInterval)
	defer purgeTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			logger.Info("scheduler berhenti")
			return nil
		case <-purgeTicker.C:
			if summary, err := purge(ctx); err != nil {
				logger.Error("pembersihan data gagal", "error", err, "dihapus", summary)
			} else {
				logger.Info("pembersihan data selesai", "dihapus", summary)
			}
		case <-ticker.C:
			n, err := expire(ctx, expiryBatch)
			if err != nil {
				logger.Error("expiry hold gagal sebagian", "error", err, "expired", n)
			} else if n > 0 {
				logger.Info("hold kedaluwarsa dilepas", "expired", n)
			}
		}
	}
}

package usecase

import (
	"context"
	"fmt"

	"github.com/viesloxy/ngawimusical-backend/app/repository"
)

const (
	purgeBatch      = 1000
	purgeMaxBatches = 20 // satu putaran paling banyak 20 batch agar tidak menahan koneksi terlalu lama
)

// MaintenanceUsecase membersihkan data yang sudah lewat masa simpan.
type MaintenanceUsecase struct {
	tx   repository.TxManager
	repo repository.MaintenanceRepository
}

func NewMaintenanceUsecase(tx repository.TxManager, repo repository.MaintenanceRepository) *MaintenanceUsecase {
	return &MaintenanceUsecase{tx: tx, repo: repo}
}

// Purge menghapus data kedaluwarsa per batch, tiap batch dalam transaksi sendiri,
// dan berhenti saat semua tabel sudah di bawah ukuran batch. Mengembalikan total per tabel.
func (m *MaintenanceUsecase) Purge(ctx context.Context) (repository.PurgeResult, error) {
	var total repository.PurgeResult
	for i := 0; i < purgeMaxBatches; i++ {
		var res repository.PurgeResult
		err := m.tx.WithTx(ctx, func(ctx context.Context, tx repository.DBTX) error {
			var err error
			res, err = m.repo.PurgeExpired(ctx, tx, purgeBatch)
			return err
		})
		if err != nil {
			return total, fmt.Errorf("purge batch %d: %w", i+1, err)
		}
		total.IdempotencyRecords += res.IdempotencyRecords
		total.RefreshTokens += res.RefreshTokens
		total.ActionTokens += res.ActionTokens
		if res.IdempotencyRecords < purgeBatch && res.RefreshTokens < purgeBatch && res.ActionTokens < purgeBatch {
			break
		}
	}
	return total, nil
}

package usecase_test

import (
	"context"
	"testing"

	"github.com/viesloxy/ngawimusical-backend/app/repository"
	"github.com/viesloxy/ngawimusical-backend/app/repository/testfake"
	"github.com/viesloxy/ngawimusical-backend/app/usecase"
)

type fakePurger struct{ batches []repository.PurgeResult }

func (f *fakePurger) PurgeExpired(context.Context, repository.DBTX, int) (repository.PurgeResult, error) {
	r := f.batches[0]
	f.batches = f.batches[1:]
	return r, nil
}

func TestPurgeKeepsGoingWhileBatchesAreFullThenStops(t *testing.T) {
	p := &fakePurger{batches: []repository.PurgeResult{{IdempotencyRecords: 1000}, {IdempotencyRecords: 1000}, {IdempotencyRecords: 7}}}

	total, err := usecase.NewMaintenanceUsecase(testfake.Tx{}, p).Purge(context.Background())

	if err != nil || total.IdempotencyRecords != 2007 || len(p.batches) != 0 {
		t.Errorf("total=%+v err=%v sisa=%d; want 2007 dan semua batch terpakai", total, err, len(p.batches))
	}
}

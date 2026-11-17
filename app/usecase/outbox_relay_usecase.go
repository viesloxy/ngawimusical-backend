package usecase

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/viesloxy/ngawimusical-backend/app/model"
	"github.com/viesloxy/ngawimusical-backend/app/repository"
)

// Publisher mengirim satu event outbox ke antrean. Harus idempoten per ev.ID:
// relay dapat mengirim ulang bila proses mati setelah publish dan sebelum penandaan terbit.
type Publisher interface {
	Publish(ctx context.Context, ev model.Outbox) error
}

// RelayResult merangkum satu putaran relay.
type RelayResult struct {
	Published int
	Failed    int
	LeaseLost int
}

// OutboxRelay memindahkan event committed dari tabel outbox ke antrean.
// Klaim dan penandaan masing-masing transaksi singkat; publish ke antrean terjadi di luar transaksi.
type OutboxRelay struct {
	tx    repository.TxManager
	repo  repository.OutboxRepository
	pub   Publisher
	owner string
	lease time.Duration
	batch int
}

func NewOutboxRelay(tx repository.TxManager, repo repository.OutboxRepository, pub Publisher, owner string, lease time.Duration, batch int) *OutboxRelay {
	return &OutboxRelay{tx: tx, repo: repo, pub: pub, owner: owner, lease: lease, batch: batch}
}

const (
	relayBackoffBase = time.Second
	relayBackoffMax  = 5 * time.Minute
)

// retryDelay adalah backoff eksponensial 1s, 2s, 4s, ... dibatasi 5 menit.
func retryDelay(attempts int) time.Duration {
	if attempts >= 9 { // 2^9 detik sudah melewati batas
		return relayBackoffMax
	}
	return min(relayBackoffBase<<attempts, relayBackoffMax)
}

func (r *OutboxRelay) RunOnce(ctx context.Context) (RelayResult, error) {
	var res RelayResult
	var batch []model.Outbox
	if err := r.tx.WithTx(ctx, func(ctx context.Context, tx repository.DBTX) error {
		var err error
		batch, err = r.repo.ClaimBatch(ctx, tx, r.owner, r.lease, r.batch)
		return err
	}); err != nil {
		return res, fmt.Errorf("klaim outbox: %w", err)
	}

	var errs []error
	for _, ev := range batch {
		if perr := r.pub.Publish(ctx, ev); perr != nil {
			err := r.tx.WithTx(ctx, func(ctx context.Context, tx repository.DBTX) error {
				return r.repo.MarkFailed(ctx, tx, ev.ID, r.owner, perr.Error(), retryDelay(ev.Attempts))
			})
			switch {
			case errors.Is(err, repository.ErrLeaseLost):
				res.LeaseLost++
			case err != nil:
				errs = append(errs, fmt.Errorf("tandai gagal %s: %w", ev.ID, err))
			default:
				res.Failed++
			}
			continue
		}

		err := r.tx.WithTx(ctx, func(ctx context.Context, tx repository.DBTX) error {
			return r.repo.MarkPublished(ctx, tx, ev.ID, r.owner)
		})
		switch {
		case errors.Is(err, repository.ErrLeaseLost):
			res.LeaseLost++
		case err != nil:
			errs = append(errs, fmt.Errorf("tandai terbit %s: %w", ev.ID, err))
		default:
			res.Published++
		}
	}
	return res, errors.Join(errs...)
}

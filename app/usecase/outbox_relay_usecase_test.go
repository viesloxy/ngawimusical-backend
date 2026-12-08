package usecase_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/viesloxy/ngawimusical-backend/app/model"
	"github.com/viesloxy/ngawimusical-backend/app/repository"
	"github.com/viesloxy/ngawimusical-backend/app/repository/testfake"
	"github.com/viesloxy/ngawimusical-backend/app/usecase"
)

type fakeOutbox struct {
	repository.OutboxRepository
	rows      []model.Outbox
	published []string
	failed    map[string]time.Duration
	lost      map[string]bool
}

func (f *fakeOutbox) ClaimBatch(context.Context, repository.DBTX, string, time.Duration, int) ([]model.Outbox, error) {
	return f.rows, nil
}
func (f *fakeOutbox) MarkPublished(_ context.Context, _ repository.DBTX, id, _ string) error {
	if f.lost[id] {
		return repository.ErrLeaseLost
	}
	f.published = append(f.published, id)
	return nil
}
func (f *fakeOutbox) MarkFailed(_ context.Context, _ repository.DBTX, id, _ string, _ string, retryIn time.Duration) error {
	if f.failed == nil {
		f.failed = map[string]time.Duration{}
	}
	f.failed[id] = retryIn
	return nil
}

type fakePublisher struct{ failIDs map[string]bool }

func (p fakePublisher) Publish(_ context.Context, ev model.Outbox) error {
	if p.failIDs[ev.ID] {
		return errors.New("redis mati")
	}
	return nil
}

func TestRelayPublishesSuccessesAndBacksOffFailuresIndependently(t *testing.T) {
	repo := &fakeOutbox{rows: []model.Outbox{{ID: "ok"}, {ID: "bad", Attempts: 3}}}
	relay := usecase.NewOutboxRelay(testfake.Tx{}, repo, fakePublisher{failIDs: map[string]bool{"bad": true}}, "relay-1", time.Minute, 50)

	res, err := relay.RunOnce(context.Background())

	if err != nil || res.Published != 1 || res.Failed != 1 {
		t.Fatalf("res=%+v err=%v; want 1 terbit dan 1 gagal", res, err)
	}
	if len(repo.published) != 1 || repo.published[0] != "ok" {
		t.Errorf("terbit=%v; want [ok]: kegagalan satu event tidak boleh menahan yang lain", repo.published)
	}
	if got := repo.failed["bad"]; got != 8*time.Second { // 1s * 2^3
		t.Errorf("backoff=%v; want 8s setelah 3 percobaan", got)
	}
}

func TestRelayBackoffIsCapped(t *testing.T) {
	repo := &fakeOutbox{rows: []model.Outbox{{ID: "bad", Attempts: 40}}}
	relay := usecase.NewOutboxRelay(testfake.Tx{}, repo, fakePublisher{failIDs: map[string]bool{"bad": true}}, "r", time.Minute, 50)

	relay.RunOnce(context.Background())

	if got := repo.failed["bad"]; got != 5*time.Minute {
		t.Errorf("backoff=%v; want dibatasi 5 menit", got)
	}
}

func TestRelayLostLeaseIsNotAnError(t *testing.T) {
	repo := &fakeOutbox{rows: []model.Outbox{{ID: "a"}, {ID: "b"}}, lost: map[string]bool{"a": true}}
	relay := usecase.NewOutboxRelay(testfake.Tx{}, repo, fakePublisher{}, "r", time.Minute, 50)

	res, err := relay.RunOnce(context.Background())

	if err != nil || res.Published != 1 || res.LeaseLost != 1 {
		t.Errorf("res=%+v err=%v; lease hilang dihitung terpisah dan tidak menghentikan batch", res, err)
	}
}

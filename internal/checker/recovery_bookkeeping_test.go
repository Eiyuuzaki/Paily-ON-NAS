package checker

import (
	"context"
	"errors"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/google/uuid"
)

type bookkeepingCountingCache struct {
	calls int
}

func (c *bookkeepingCountingCache) TriggerRebuild(ctx context.Context) {
	c.calls++
}

func (c *bookkeepingCountingCache) DistributionSelection() map[uuid.UUID]struct{} {
	return nil
}

var _ CacheRebuildPort = (*bookkeepingCountingCache)(nil)

func TestBookkeepingContextSurvivesParentCancellation(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	cancel()

	// F1-7: bookkeeping must remain usable after processing is cancelled.
	ctx, stop := bookkeepingContext(parent)
	defer stop()

	if err := ctx.Err(); err != nil {
		t.Fatalf("bookkeeping context is already cancelled: %v", err)
	}
	if _, ok := ctx.Deadline(); !ok {
		t.Fatal("bookkeeping context has no deadline")
	}
}

func TestDeadLetterRunsTailEffects(t *testing.T) {
	db := dbtest.Open(t,
		dbtest.Step{
			SQL:   `UPDATE "check_works"`,
			Write: true,
		},
		dbtest.Step{
			SQL:   "BEGIN",
			Write: true,
			Err:   dbtest.ErrRead,
		},
	)
	cache := &bookkeepingCountingCache{}
	h := &Handler{db: db, cache: cache}
	work := model.CheckWork{
		RunID:    uuid.New(),
		Attempts: checkWorkMaxAttempts - 1,
	}

	// F1-7: reaching the cap runs assignment and rebuild even when
	// assignment fails; refresh must be skipped after that failure.
	more, err := h.recordFailedAttempt(context.Background(), work, errors.New("boom"))
	if err != nil {
		t.Fatalf("recordFailedAttempt returned an error: %v", err)
	}
	if !more {
		t.Fatal("recordFailedAttempt returned more=false after dead-lettering")
	}
	if cache.calls != 1 {
		t.Fatalf("TriggerRebuild calls = %d, want 1", cache.calls)
	}
}

func TestRecordFailedAttemptCASMissesKeepOriginalErrorOut(t *testing.T) {
	db := dbtest.Open(t,
		dbtest.Step{
			SQL:     `UPDATE "check_works"`,
			Write:   true,
			NoMatch: true,
		},
	)
	cache := &bookkeepingCountingCache{}
	h := &Handler{db: db, cache: cache}
	work := model.CheckWork{
		RunID:    uuid.New(),
		Attempts: checkWorkMaxAttempts - 1,
	}

	// F1-7: a CAS miss logs the original failure but neither returns it
	// nor repeats another transition's tail effects.
	more, err := h.recordFailedAttempt(context.Background(), work, errors.New("boom"))
	if err != nil {
		t.Fatalf("recordFailedAttempt returned an error on CAS miss: %v", err)
	}
	if !more {
		t.Fatal("recordFailedAttempt returned more=false on CAS miss")
	}
	if cache.calls != 0 {
		t.Fatalf("TriggerRebuild calls = %d on CAS miss, want 0", cache.calls)
	}
}

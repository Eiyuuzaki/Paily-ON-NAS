package scoring

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
)

func TestMF8RefreshLoadParamsFailureRestoresChanged(t *testing.T) {
	db := dbtest.Open(t, dbtest.Step{
		SQL: "configs",
		Err: dbtest.ErrRead,
	})
	svc := NewService(db)
	svc.pendingChanged = map[string]struct{}{
		"score_max_latency_ms": {},
	}
	// R11/A1: a failed refresh arms a background retry; keep it from firing
	// into the dbtest mock after this test ends.
	svc.retryBackoffBase = time.Hour
	t.Cleanup(func() {
		svc.refreshMu.Lock()
		svc.cancelRefreshRetryLocked()
		svc.refreshMu.Unlock()
	})
	changed := map[string]struct{}{
		"score_curve":       {},
		"score_decay_alpha": {},
	}

	updated, err := svc.RefreshAfterConfigChange(context.Background(), changed)
	if !errors.Is(err, dbtest.ErrRead) {
		t.Fatalf("RefreshAfterConfigChange error = %v, want injected config read failure", err)
	}
	if updated != 0 {
		t.Fatalf("updated = %d, want 0 when loading parameters fails", updated)
	}

	svc.refreshMu.Lock()
	defer svc.refreshMu.Unlock()

	want := map[string]struct{}{
		"score_max_latency_ms": {},
		"score_curve":          {},
		"score_decay_alpha":    {},
	}
	if len(svc.pendingChanged) != len(want) {
		t.Fatalf("pendingChanged = %v, want complete merged change set %v",
			svc.pendingChanged, want)
	}
	for key := range want {
		if _, ok := svc.pendingChanged[key]; !ok {
			t.Errorf("pendingChanged lost %q after loading parameters failed", key)
		}
	}
}

// This is the internal-state fallback: the run inherits pending changes,
// clears pendingChanged while merging, and then fails with a cancelled context.
// No worker scheduling or concurrent dbtest step ordering is assumed. This
// checks restoration after failure, not a particular worker UPDATE failure.
func TestMF8RefreshFailureRestoresInheritedPendingChanged(t *testing.T) {
	db := dbtest.Open(t)
	svc := NewService(db)
	svc.pendingChanged = map[string]struct{}{
		"score_curve":               {},
		"check_speed_refresh_hours": {},
	}
	// R11/A1: a failed refresh arms a background retry; keep it from firing
	// into the dbtest mock after this test ends.
	svc.retryBackoffBase = time.Hour
	t.Cleanup(func() {
		svc.refreshMu.Lock()
		svc.cancelRefreshRetryLocked()
		svc.refreshMu.Unlock()
	})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	updated, err := svc.RefreshAfterConfigChange(ctx, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("RefreshAfterConfigChange error = %v, want context.Canceled", err)
	}
	if updated != 0 {
		t.Fatalf("updated = %d, want 0 for an already cancelled refresh", updated)
	}

	svc.refreshMu.Lock()
	defer svc.refreshMu.Unlock()

	if len(svc.pendingChanged) != 2 {
		t.Fatalf("pendingChanged = %v, want both inherited changes restored",
			svc.pendingChanged)
	}
	for _, key := range []string{"score_curve", "check_speed_refresh_hours"} {
		if _, ok := svc.pendingChanged[key]; !ok {
			t.Errorf("pendingChanged lost inherited key %q after failure", key)
		}
	}
}

func TestRefreshAfterConfigChangeClearsUnrelatedPending(t *testing.T) {
	const unrelatedKey = "some_unrelated_key"
	if _, ok := scoreAffectingKeys[unrelatedKey]; ok {
		t.Fatalf("%q must not affect stored scores", unrelatedKey)
	}

	// db stays nil: the !AffectsStoredScores path returns before loadParams.
	svc := &Service{
		pendingChanged: map[string]struct{}{
			unrelatedKey: {},
		},
	}
	changed := map[string]struct{}{unrelatedKey: {}}
	if _, err := svc.RefreshAfterConfigChange(context.Background(), changed); err != nil {
		t.Fatalf("RefreshAfterConfigChange() error = %v", err)
	}

	svc.refreshMu.Lock()
	defer svc.refreshMu.Unlock()
	if len(svc.pendingChanged) != 0 {
		t.Fatalf("pendingChanged = %v, want empty after unrelated-only change", svc.pendingChanged)
	}
}

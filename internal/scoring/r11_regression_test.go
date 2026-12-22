package scoring

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// R11/A6: anchor floats must clamp into [1, 600000] instead of overflowing
// the int conversion.
func TestClampAnchorMs(t *testing.T) {
	cases := []struct {
		in   float64
		want int
	}{
		{math.NaN(), 1},
		{math.Inf(-1), 1},
		{-5, 1},
		{0, 1},
		{0.5, 1},
		{1, 1},
		{1500.9, 1500},
		{600000, 600000},
		{600001, 600000},
		{1e12, 600000},
		{math.Inf(1), 600000},
	}
	for _, c := range cases {
		if got := clampAnchorMs(c.in); got != c.want {
			t.Errorf("clampAnchorMs(%v) = %d, want %d", c.in, got, c.want)
		}
	}
}

// R11/A5: a worker panic must surface as an error, not success.
func TestRecoverRefreshPanic(t *testing.T) {
	if err := recoverRefreshPanic(func() error { panic("boom") }); err == nil {
		t.Fatal("panic must convert to a non-nil error")
	}
	sentinel := errors.New("nope")
	if err := recoverRefreshPanic(func() error { return sentinel }); !errors.Is(err, sentinel) {
		t.Fatalf("error passthrough = %v, want %v", err, sentinel)
	}
	if err := recoverRefreshPanic(func() error { return nil }); err != nil {
		t.Fatalf("nil passthrough = %v, want nil", err)
	}
}

// R11/A2: a load superseded by a newer publish must not overwrite the fresh
// cache, and must not publish its snapshot.
func TestStoreParamsStaleGenerationDropped(t *testing.T) {
	svc := &Service{}
	fresh := scoreParams{alpha: 0.9, snap: &scoringSnapshot{SpeedAnchorKbps: 111}}
	svc.mu.Lock()
	svc.params = fresh
	svc.paramsExpireAt = time.Now().Add(time.Minute)
	svc.paramsGeneration = 7
	svc.mu.Unlock()
	before := scoringSnap.Load()

	stale := scoreParams{alpha: 0.1, snap: &scoringSnapshot{SpeedAnchorKbps: 222}}
	got := svc.storeParams(6, stale)
	if got.alpha != fresh.alpha {
		t.Fatalf("stale store returned alpha %v, want fresh %v", got.alpha, fresh.alpha)
	}
	if scoringSnap.Load() != before {
		t.Fatal("stale store published its snapshot")
	}
	svc.mu.RLock()
	defer svc.mu.RUnlock()
	if svc.params.alpha != fresh.alpha || svc.paramsGeneration != 7 {
		t.Fatalf("cache overwritten by stale load: %+v gen %d", svc.params, svc.paramsGeneration)
	}
}

// R11/A1: a failed refresh retries on its own and drains pendingChanged
// without waiting for the next config change.
func TestRefreshFailureRetriesAndDrainsPending(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "retry.db")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Config{}, &model.Node{}, &model.NodeDeepCheck{}, &model.NodeTagScore{}); err != nil {
		t.Fatal(err)
	}
	svc := NewService(db)
	svc.retryBackoffBase = 200 * time.Millisecond
	t.Cleanup(func() {
		svc.refreshMu.Lock()
		svc.cancelRefreshRetryLocked()
		svc.refreshMu.Unlock()
	})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := svc.RefreshAfterConfigChange(ctx, map[string]struct{}{"score_curve": {}}); err == nil {
		t.Fatal("cancelled refresh must fail")
	}
	// The failure must leave pending work AND an armed retry; without
	// this the drain loop below also passes if nothing was ever queued
	// (cross-review R11).
	svc.refreshMu.Lock()
	pendingAfterFail, armedAfterFail := len(svc.pendingChanged), svc.retryTimer != nil
	svc.refreshMu.Unlock()
	if pendingAfterFail == 0 || !armedAfterFail {
		t.Fatalf("after failed refresh pending=%d armed=%v, want pending>0 and armed", pendingAfterFail, armedAfterFail)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		svc.refreshMu.Lock()
		pending := len(svc.pendingChanged)
		armed := svc.retryTimer != nil
		svc.refreshMu.Unlock()
		if pending == 0 && !armed {
			return // retry ran, succeeded, drained and disarmed
		}
		if time.Now().After(deadline) {
			t.Fatalf("pendingChanged never drained by retry (pending=%d armed=%v)", pending, armed)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

package scoring

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
)

// R10-6: neutral < unusable (dirty config bypassing API validation)
// must not zero unmeasured nodes; measured readings below the
// unusable floor still score 0.
func TestSpeedMultiplierUnmeasuredSurvivesNeutralBelowUnusable(t *testing.T) {
	snap := &scoringSnapshot{
		SpeedAnchorKbps:   32000,
		SpeedNeutralKbps:  100,
		SpeedMultMin:      0.45,
		SpeedMultMax:      1.15,
		SpeedUnusableKbps: 400,
	}
	if got := speedMultiplier(0, snap); math.Abs(got-1.0) > 1e-9 {
		t.Fatalf("unmeasured multiplier = %v, want neutral 1.0", got)
	}
	if got := speedMultiplier(100, snap); got != 0 {
		t.Fatalf("measured 100kbps multiplier = %v, want 0 below unusable floor", got)
	}
}

// R10-4: params carry the snapshot generation they were loaded with;
// a later refresh swapping the global must not change what an
// already-loaded params generation computes with.
func TestLoadParamsBundlesSnapshotGeneration(t *testing.T) {
	prev := *scoringSnap.Load()
	t.Cleanup(func() { scoringSnap.Store(&prev) })

	db := dbtest.Open(t, dbtest.Step{
		SQL: "configs", Columns: "key value",
		Rows: []dbtest.Row{{"score_speed_neutral_kbps", "1111"}},
	})
	svc := NewService(db)
	params, err := svc.loadParams(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if params.snapshot().SpeedNeutralKbps != 1111 {
		t.Fatalf("bundled neutral = %v, want 1111", params.snapshot().SpeedNeutralKbps)
	}
	// A concurrent refresh publishes a new global generation; the
	// already-loaded params must keep their own.
	scoringSnap.Store(&scoringSnapshot{SpeedNeutralKbps: 2222})
	if params.snapshot().SpeedNeutralKbps != 1111 {
		t.Fatalf("params generation moved with global: %v, want 1111",
			params.snapshot().SpeedNeutralKbps)
	}
	if params.speedNeutralKbps != params.snapshot().SpeedNeutralKbps {
		t.Fatalf("params/snapshot disagree: %v vs %v",
			params.speedNeutralKbps, params.snapshot().SpeedNeutralKbps)
	}
}

// R10-5: an aggregate load that started before a newer publish must
// not overwrite the newer cache entry when it stores.
func TestStoreAggParamsRejectsStaleGeneration(t *testing.T) {
	svc := &Service{}
	// Simulate: load A captures generation 0, then a publish lands.
	staleGeneration := svc.aggGeneration
	newer := scoreParams{gradeSMin: 0.9}
	svc.aggParams = newer
	svc.aggExpireAt = time.Now().Add(time.Minute)
	svc.aggGeneration++

	got := svc.storeAggParams(staleGeneration, scoreParams{gradeSMin: 0.5})
	if got.gradeSMin != 0.9 || svc.aggParams.gradeSMin != 0.9 {
		t.Fatalf("stale aggregate load overwrote cache: got %v cached %v, want 0.9",
			got.gradeSMin, svc.aggParams.gradeSMin)
	}

	// A load from the current generation still stores.
	got = svc.storeAggParams(svc.aggGeneration, scoreParams{gradeSMin: 0.7})
	if got.gradeSMin != 0.7 || svc.aggParams.gradeSMin != 0.7 {
		t.Fatalf("current aggregate load not stored: got %v cached %v",
			got.gradeSMin, svc.aggParams.gradeSMin)
	}
}

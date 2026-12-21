package scoring

import (
	"math"
	"testing"
)

// A18: explicit zero config values must take effect instead of falling
// back to defaults (the config contract allows 0 for these keys).
func TestExplicitZeroScoringParamsTakeEffect(t *testing.T) {
	snap := &scoringSnapshot{SpeedMultMin: 0, SpeedMultMax: 0, SpeedUnusableKbps: 0}
	if got := snap.multMin(); got != 0 {
		t.Fatalf("multMin() = %v, want explicit 0", got)
	}
	if got := snap.multMax(); got != 0 {
		t.Fatalf("multMax() = %v, want explicit 0", got)
	}
	if got := snap.unusable(); got != 0 {
		t.Fatalf("unusable() = %v, want explicit 0 (line disabled)", got)
	}
	// With the unusable line disabled, a slow measured node keeps its
	// curve multiplier instead of being zeroed.
	if got := speedMultiplier(100, snap); got == 0 {
		t.Fatalf("speedMultiplier(100) = 0 with unusable line disabled")
	}
	// Negative dirty values still fall back to defaults.
	dirty := &scoringSnapshot{SpeedMultMin: -1, SpeedUnusableKbps: -5}
	if got := dirty.multMin(); got != defaultSpeedMultMin {
		t.Fatalf("multMin() dirty = %v, want default %v", got, defaultSpeedMultMin)
	}
	if got := dirty.unusable(); got != defaultSpeedUnusableKbps {
		t.Fatalf("unusable() dirty = %v, want default %v", got, defaultSpeedUnusableKbps)
	}
}

// A18: zero jitter/failure penalties disable the penalty terms.
func TestEffLatencyZeroPenalties(t *testing.T) {
	if got := effLatency(100, 50, 1, 2, 0, 0); got != 100 {
		t.Fatalf("effLatency with zero penalties = %v, want pure latency 100", got)
	}
	if got := effLatency(100, 50, 1, 2, -1, -1); got <= 100 {
		t.Fatalf("effLatency with dirty negative penalties = %v, want default penalties applied (>100)", got)
	}
}

// A18: a tiny latency-curve k must produce a finite score (Log1p), where
// Log(1+k) rounded to 0 and yielded NaN.
func TestScoreLatencyCurveTinyKFinite(t *testing.T) {
	for _, x := range []float64{0, 0.25, 0.5, 1} {
		got := scoreLatencyCurve(1e-18, x)
		if math.IsNaN(got) || math.IsInf(got, 0) {
			t.Fatalf("scoreLatencyCurve(1e-18, %v) = %v, want finite", x, got)
		}
		if got < 0 || got > 1 {
			t.Fatalf("scoreLatencyCurve(1e-18, %v) = %v, want within [0,1]", x, got)
		}
	}
	if got := scoreLatencyCurve(0.3, 0); got != 1 {
		t.Fatalf("scoreLatencyCurve(0.3, 0) = %v, want 1", got)
	}
}

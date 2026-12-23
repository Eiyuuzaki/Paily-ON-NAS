package scoring

import (
	"context"
	"math"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
)

// Absent config keys load as defaults; a stored "0" loads as an explicit
// zero. The loader, not the accessors, distinguishes the two.
func TestLoadParamsAbsentVsStoredZero(t *testing.T) {
	t.Cleanup(func() {
		scoringSnap.Store(&scoringSnapshot{
			SpeedAnchorKbps:   defaultSpeedAnchorKbps,
			SpeedNeutralKbps:  defaultSpeedNeutralKbps,
			SpeedMultMin:      defaultSpeedMultMin,
			SpeedMultMax:      defaultSpeedMultMax,
			SpeedUnusableKbps: defaultSpeedUnusableKbps,
			SpeedGateKbps:     defaultSpeedGateKbps,
			SpeedGatePenalty:  defaultSpeedGatePenalty,
			UnmeasuredCap:     defaultUnmeasuredScoreCap,
			JitterMedian:      true,
		})
	})

	check := func(rows []dbtest.Row, want [4]float64) {
		t.Helper()
		db := dbtest.Open(t, dbtest.Step{SQL: "configs", Columns: "key value", Rows: rows})
		params, err := NewService(db).loadParams(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		got := [4]float64{
			params.speedMultMin, params.speedMultMax,
			params.speedUnusableKbps, params.jitterWeight,
		}
		if got != want {
			t.Fatalf("loaded params = %v, want %v", got, want)
		}
	}

	check(nil, [4]float64{
		defaultSpeedMultMin, defaultSpeedMultMax,
		defaultSpeedUnusableKbps, defaultJitterWeight,
	})
	check([]dbtest.Row{
		{"score_speed_mult_min", "0"},
		{"score_speed_mult_max", "0"},
		{"score_speed_unusable_kbps", "0"},
		{"grade_jitter_weight", "0"},
	}, [4]float64{})
}

func TestFiniteOrZero(t *testing.T) {
	for _, tt := range []struct {
		name  string
		value float64
		want  float64
	}{
		{"NaN", math.NaN(), 0},
		{"+Inf", math.Inf(1), 0},
		{"-Inf", math.Inf(-1), 0},
		{"zero", 0, 0},
		{"positive", 12.5, 12.5},
		{"negative", -12.5, -12.5},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := finiteOrZero(tt.value); got != tt.want {
				t.Fatalf("finiteOrZero(%v) = %v, want %v", tt.value, got, tt.want)
			}
		})
	}
}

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

// R15 D-01: a finite-but-huge penalty config (fail cost / jitter weight
// accept any finite non-negative value) must clamp to the MaxInt32 cap
// instead of overflowing int(eff) into a negative eff_latency_ms, which
// downstream reads as the <= 0 "unknown" sentinel.
func TestClampEffLatency(t *testing.T) {
	const maxEffLatencyMs = float64(math.MaxInt32)

	if got := clampEffLatency(effLatency(100, 0, 1, 2, 1, 1e19)); got != maxEffLatencyMs {
		t.Fatalf("clamped fail-cost latency = %v, want %v", got, maxEffLatencyMs)
	}
	if got := clampEffLatency(effLatency(100, 10, 2, 2, 1e19, 0)); got != maxEffLatencyMs {
		t.Fatalf("clamped jitter latency = %v, want %v", got, maxEffLatencyMs)
	}
	if got := int(clampEffLatency(effLatency(100, 0, 1, 2, 1, 1e19))); got != math.MaxInt32 {
		t.Fatalf("persisted eff_latency_ms = %d, want %d (not negative)", got, math.MaxInt32)
	}
	if got := clampEffLatency(math.Inf(1)); got != maxEffLatencyMs {
		t.Fatalf("clampEffLatency(+Inf) = %v, want %v", got, maxEffLatencyMs)
	}
	if got := clampEffLatency(math.Inf(-1)); got != 0 {
		t.Fatalf("clampEffLatency(-Inf) = %v, want 0", got)
	}
	if got := clampEffLatency(effLatency(100, 10, 2, 2, 1e308, 0)); got != maxEffLatencyMs {
		t.Fatalf("clamped overflow latency = %v, want %v", got, maxEffLatencyMs)
	}
	if got := clampEffLatency(math.NaN()); got != 0 {
		t.Fatalf("clampEffLatency(NaN) = %v, want 0", got)
	}
	if got := clampEffLatency(-1); got != 0 {
		t.Fatalf("clampEffLatency(-1) = %v, want 0 sentinel", got)
	}
	if got := clampEffLatency(0); got != 0 {
		t.Fatalf("clampEffLatency(0) = %v, want 0 sentinel", got)
	}
	if got := clampEffLatency(123.5); got != 123.5 {
		t.Fatalf("clampEffLatency(123.5) = %v, want unchanged 123.5", got)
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

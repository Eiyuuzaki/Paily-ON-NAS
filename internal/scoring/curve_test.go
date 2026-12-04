package scoring

import (
	"math"
	"testing"
)

// A node at the anchor should read the same on both curves' scale endpoints:
// exp gives 1/e for the saturated case, and never worse than 0.
//
// The expected value carries the speed multiplier: this record has no speed
// reading, so it is scored as if it sat at the pool median, which scales the
// quality term by mult(neutral).
func TestExpCurveAnchorValue(t *testing.T) {
	// latency-only contribution at exactly the anchor, stability near zero.
	// arg order: alpha, wLatency, wStability, wSpeed, latencyCurveK, ...
	got := computeScore(recs(1500, 0, 5), 0.7, 0.7, 0.0, 0.55, 0.3, 70, 1500, 400, curveExp)
	// score = exp(-1)*1.0 (all weight on latency when wStability=0), times the
	// unmeasured speed multiplier.
	want := math.Exp(-1) * unmeasuredMultiplier()
	if math.Abs(got-want) > 1e-6 {
		t.Fatalf("at the anchor with latency-only weight: got %.6f want %.6f", got, want)
	}
}

// unmeasuredMultiplier is the factor an unmeasured node's quality is scaled by.
func unmeasuredMultiplier() float64 {
	x := math.Log10(math.Max(defaultSpeedNeutralKbps, 1)) /
		math.Log10(math.Max(defaultSpeedAnchorKbps, 10))
	if x > 1 {
		x = 1
	}
	return defaultSpeedMultMin + (defaultSpeedMultMax-defaultSpeedMultMin)*x
}

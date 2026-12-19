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
	got := computeScore(recs(1500, 0, 5), 0.7, 0.7, 0.0, 0.55, 0.3, 70, 1500, 400, curveExp, scoringSnap.Load(), speedOf(recs(1500, 0, 5)))
	// score = exp(-1)*1.0 (all weight on latency when wStability=0), times the
	// unmeasured speed multiplier.
	// unmeasured: the record carries no speed, so it scores at the pool median.
	want := math.Exp(-1) * speedMultiplier(0, scoringSnap.Load())
	if math.Abs(got-want) > 1e-6 {
		t.Fatalf("at the anchor with latency-only weight: got %.6f want %.6f", got, want)
	}
}

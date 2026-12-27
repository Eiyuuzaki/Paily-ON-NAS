package scoring

import "testing"

// F11: a cap just below the S line (0.8499999 < 0.85) must not round up
// to 0.85 at 6 decimal places, in either the stored score or its
// explanation. A measured node is not capped and may clear the line.
func TestUnmeasuredCapRoundingNeverCrossesCap(t *testing.T) {
	setUnmeasuredCap(t, 0.8499999)
	records := recs(15, 1, 5)
	got := computeScore(records, 0.7, 0.7, 0.3, 0.55, 0.3, 70, 1500, 400, curveExp, scoringSnap.Load(), 0)
	if got >= 0.85 {
		t.Fatalf("unmeasured score rounded over cap to %.6f, want < 0.85", got)
	}
	if got != 0.849999 {
		t.Fatalf("unmeasured score = %.6f, want 0.849999 (floor of cap at 6dp)", got)
	}
	bd := ExplainScore(records, BreakdownParams{
		Alpha: 0.7, WLatency: 0.7, WStability: 0.3, LatencyCurveK: 0.3,
		JitterLinearThresholdMs: 70, LatencyAnchorMs: 1500, JitterAnchorMs: 400,
		Curve: curveExp,
	}, scoringSnap.Load(), 0)
	if bd.Score != got {
		t.Fatalf("explanation score %.6f != stored score %.6f", bd.Score, got)
	}
	if !bd.CapApplied {
		t.Fatal("explanation must report the cap as applied")
	}
	// Measured control: same profile with a fast reading clears 0.85.
	measured := computeScore(records, 0.7, 0.7, 0.3, 0.55, 0.3, 70, 1500, 400, curveExp, scoringSnap.Load(), 200000)
	if measured < 0.85 {
		t.Fatalf("measured fast node = %.6f, want >= 0.85 (cap must not apply)", measured)
	}
	// Boundary below: cap already at 6dp is kept exactly.
	if q := quantizeScore(0.9, 0.849999, true); q != 0.849999 {
		t.Fatalf("quantizeScore cap 0.849999 = %v", q)
	}
	if q := quantizeScore(0.8499999, 0, false); q != 0.85 {
		t.Fatalf("quantizeScore uncapped = %v, want normal rounding 0.85", q)
	}
}

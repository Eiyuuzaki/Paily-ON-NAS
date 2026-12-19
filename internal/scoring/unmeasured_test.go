package scoring

import (
	"math"
	"testing"
)

// setUnmeasuredCap pins the unmeasured ceiling for one test.
func setUnmeasuredCap(t *testing.T, v float64) {
	t.Helper()
	prev := *scoringSnap.Load()
	updateScoringSnapshot(func(s *scoringSnapshot) { s.UnmeasuredCap = v })
	t.Cleanup(func() { scoringSnap.Store(&prev) })
}

// TestUnmeasuredCappedBelowTopGrade is the regression for 2026-12-07: 11 alive
// nodes were graded S (score >= 0.85) with zero throughput readings, and two of
// them shipped in the subscription with no speed label. They rank on latency and
// jitter alone, which is a legitimate ordering but not evidence of a usable link,
// so they may not occupy the top grade.
func TestUnmeasuredCappedBelowTopGrade(t *testing.T) {
	setUnmeasuredCap(t, 0.84)

	// A near-perfect latency/jitter profile with no speed reading.
	unmeasured := computeScore(recs(50, 1, 5), 0.7, 0.7, 0.3, 0.55, 0.3, 70, 1500, 400, curveExp, scoringSnap.Load(), speedOf(recs(50, 1, 5)))
	if unmeasured > 0.84+1e-9 {
		t.Fatalf("unmeasured node must be capped at 0.84, got %.6f", unmeasured)
	}

	// The same profile WITH a fast reading must clear the cap — otherwise the
	// ceiling would punish measurement instead of ignorance.
	measured := recs(50, 1, 5)
	measured[0].SpeedKbps = 200000
	got := computeScore(measured, 0.7, 0.7, 0.3, 0.55, 0.3, 70, 1500, 400, curveExp, scoringSnap.Load(), speedOf(measured))
	if got <= 0.84 {
		t.Fatalf("a measured fast node must clear the cap, got %.6f", got)
	}
}

// TestUnmeasuredCapOnlyBitesHighScores: the cap is a ceiling, not a penalty, so
// a slow-but-unmeasured node keeps its (already low) score untouched.
func TestUnmeasuredCapOnlyBitesHighScores(t *testing.T) {
	setUnmeasuredCap(t, 0.84)
	slow := computeScore(recs(1400, 300, 5), 0.7, 0.7, 0.3, 0.55, 0.3, 70, 1500, 400, curveExp, scoringSnap.Load(), speedOf(recs(1400, 300, 5)))
	if slow >= 0.84 {
		t.Fatalf("this fixture is meant to sit below the cap, got %.6f", slow)
	}
	setUnmeasuredCap(t, 0)
	slowNoCap := computeScore(recs(1400, 300, 5), 0.7, 0.7, 0.3, 0.55, 0.3, 70, 1500, 400, curveExp, scoringSnap.Load(), speedOf(recs(1400, 300, 5)))
	if math.Abs(slow-slowNoCap) > 1e-9 {
		t.Fatalf("the cap must not change nodes already below it: %.6f vs %.6f", slow, slowNoCap)
	}
}

// TestUnmeasuredCapZeroDisables is the rollback contract.
func TestUnmeasuredCapZeroDisables(t *testing.T) {
	setUnmeasuredCap(t, 0)
	got := computeScore(recs(50, 1, 5), 0.7, 0.7, 0.3, 0.55, 0.3, 70, 1500, 400, curveExp, scoringSnap.Load(), speedOf(recs(50, 1, 5)))
	if got <= 0.84 {
		t.Fatalf("cap 0 must disable the ceiling, got %.6f", got)
	}
}

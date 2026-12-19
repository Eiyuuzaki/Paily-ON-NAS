package scoring

import (
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
)

// oneSpikeRecords builds a window of mostly-fast samples with a single huge
// jitter spike — the shape a fast node with one outlier probe shows (p50 ~1ms,
// p90 ~1s).
func oneSpikeRecords() []model.NodeDeepCheck {
	recs := make([]model.NodeDeepCheck, 0, 8)
	for i := 0; i < 8; i++ {
		j := 3
		if i == 0 {
			j = 2000 // newest sample is the outlier spike
		}
		recs = append(recs, model.NodeDeepCheck{AvgLatencyMs: 200, JitterMs: j, SpeedKbps: 5000})
	}
	return recs
}

// Median jitter aggregation must not be dragged down by a single spike: the whole
// point of the 2026-12-11 change is that one ~2s sample among ~3ms samples keeps a
// fast node's stability score. Mean (old) is measurably worse on the same window.
func TestMedianJitterIgnoresSingleSpike(t *testing.T) {
	prev := *scoringSnap.Load()
	defer scoringSnap.Store(&prev)

	recs := oneSpikeRecords()

	updateScoringSnapshot(func(s *scoringSnapshot) { s.JitterMedian = false }) // mean (old behaviour)
	meanScore := computeScore(recs, 0.7, 0.7, 0.3, 0.55, 0.3, 200, 775, 60, curveExp, scoringSnap.Load(), speedOf(recs))

	updateScoringSnapshot(func(s *scoringSnapshot) { s.JitterMedian = true }) // median (robust)
	medScore := computeScore(recs, 0.7, 0.7, 0.3, 0.55, 0.3, 200, 775, 60, curveExp, scoringSnap.Load(), speedOf(recs))

	if !(medScore > meanScore) {
		t.Fatalf("median jitter should outscore mean on a single spike: median=%.6f mean=%.6f", medScore, meanScore)
	}
}

// computeScore and ExplainScore must agree under the median mode, or the UI's
// score breakdown would disagree with the stored number.
func TestComputeScoreAndExplainAgreeUnderMedian(t *testing.T) {
	prev := *scoringSnap.Load()
	defer scoringSnap.Store(&prev)
	updateScoringSnapshot(func(s *scoringSnapshot) { s.JitterMedian = true })

	recs := oneSpikeRecords()
	score := computeScore(recs, 0.7, 0.7, 0.3, 0.55, 0.3, 200, 775, 60, curveExp, scoringSnap.Load(), speedOf(recs))
	b := ExplainScore(recs, BreakdownParams{
		Alpha:                   0.7,
		WLatency:                0.7,
		WStability:              0.3,
		LatencyCurveK:           0.3,
		JitterLinearThresholdMs: 200,
		LatencyAnchorMs:         775,
		JitterAnchorMs:          60,
		Curve:                   curveExp,
	}, scoringSnap.Load(), speedOf(recs))
	if diff := score - b.Score; diff > 1e-6 || diff < -1e-6 {
		t.Fatalf("computeScore(%v) != ExplainScore(%v) under median", score, b.Score)
	}
}

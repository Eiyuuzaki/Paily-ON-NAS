package scoring

import (
	"math"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
)

// ExplainScore duplicates computeScore's arithmetic so the UI can show the
// parts. A duplicate that drifts is worse than no breakdown at all, so this test
// pins the two together on the same inputs.
func TestExplainScoreMatchesComputeScore(t *testing.T) {
	const (
		alpha           = 0.7
		wLatency        = 0.7
		wStability      = 0.3
		wSpeed          = 0.55
		latencyCurveK   = 0.3
		jitterLinearMs  = 200.0
		latencyAnchorMs = 775.0
		jitterAnchorMs  = 60.0
	)

	cases := []struct {
		name    string
		records []model.NodeDeepCheck
		curve   string
	}{
		{
			name: "fast and close",
			records: []model.NodeDeepCheck{
				{AvgLatencyMs: 42, JitterMs: 3, SpeedKbps: 25000},
			},
			curve: curveExp,
		},
		{
			name: "slow but close",
			records: []model.NodeDeepCheck{
				{AvgLatencyMs: 45, JitterMs: 2, SpeedKbps: 741},
			},
			curve: curveExp,
		},
		{
			name: "unusable throughput",
			records: []model.NodeDeepCheck{
				{AvgLatencyMs: 40, JitterMs: 1, SpeedKbps: 200},
			},
			curve: curveExp,
		},
		{
			name: "no speed reading falls back to neutral",
			records: []model.NodeDeepCheck{
				{AvgLatencyMs: 90, JitterMs: 8},
			},
			curve: curveExp,
		},
		{
			name: "speed taken from an older row",
			records: []model.NodeDeepCheck{
				{AvgLatencyMs: 60, JitterMs: 4},                  // newest: latency only
				{AvgLatencyMs: 70, JitterMs: 5, SpeedKbps: 9000}, // has the reading
			},
			curve: curveExp,
		},
		{
			name: "log curve",
			records: []model.NodeDeepCheck{
				{AvgLatencyMs: 120, JitterMs: 30, SpeedKbps: 4000},
			},
			curve: curveLog,
		},
		{
			name: "failed probe marks latency unknown",
			records: []model.NodeDeepCheck{
				{AvgLatencyMs: -1, JitterMs: -1, SpeedKbps: 12000},
			},
			curve: curveExp,
		},
	}

	for _, c := range cases {
		want := computeScore(c.records, alpha, wLatency, wStability, wSpeed,
			latencyCurveK, jitterLinearMs, latencyAnchorMs, jitterAnchorMs, c.curve)

		got := ExplainScore(c.records, BreakdownParams{
			Alpha:                   alpha,
			WLatency:                wLatency,
			WStability:              wStability,
			LatencyCurveK:           latencyCurveK,
			JitterLinearThresholdMs: jitterLinearMs,
			LatencyAnchorMs:         latencyAnchorMs,
			JitterAnchorMs:          jitterAnchorMs,
			Curve:                   c.curve,
		})

		// computeScore rounds to 6 decimal places before returning, so the two
		// agree to that precision and no further.
		if math.Abs(got.Score-want) > 1e-6 {
			t.Errorf("%s: ExplainScore.Score = %.9f, computeScore = %.9f", c.name, got.Score, want)
		}
		// ExplainScore must report the unrounded value the UI displays, so it can
		// never exceed computeScore's rounded result by more than half a unit in
		// the last place.
		if got.Score-want > 5e-7 || want-got.Score > 1e-6 {
			t.Errorf("%s: rounding drift too large: %.9f vs %.9f", c.name, got.Score, want)
		}
		if got.Score > 0 && got.SpeedMultiplier <= 0 {
			t.Errorf("%s: score %.3f with a zero multiplier is impossible", c.name, got.Score)
		}
	}
}

// A reading below the unusable floor must zero the score outright, not merely
// depress it: 200 kbps cannot load a page whatever its latency.
func TestExplainScoreZeroesUnusableThroughput(t *testing.T) {
	got := ExplainScore(
		[]model.NodeDeepCheck{{AvgLatencyMs: 30, JitterMs: 1, SpeedKbps: 200}},
		BreakdownParams{Alpha: 0.7, WLatency: 0.7, WStability: 0.3, Curve: curveExp},
	)
	if got.SpeedMultiplier != 0 {
		t.Fatalf("multiplier = %v, want 0 below the unusable floor", got.SpeedMultiplier)
	}
	if got.Score != 0 {
		t.Fatalf("score = %v, want 0", got.Score)
	}
	if got.Quality <= 0 {
		t.Fatal("quality should still be reported so the UI can explain the loss")
	}
}

// No records must produce a zero breakdown rather than a NaN from dividing by
// an empty weight sum.
func TestExplainScoreEmptyRecords(t *testing.T) {
	got := ExplainScore(nil, BreakdownParams{Alpha: 0.7, WLatency: 0.7, WStability: 0.3, Curve: curveExp})
	if got.Score != 0 || got.Quality != 0 || math.IsNaN(got.Quality) {
		t.Fatalf("empty records produced %+v", got)
	}
}

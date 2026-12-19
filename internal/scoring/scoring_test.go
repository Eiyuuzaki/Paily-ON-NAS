package scoring

import (
	"math"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
)

// speedOf replicates the pre-4-4 in-window evidence pick for tests that
// exercise computeScore directly: the first positive reading, newest first.
// Production evidence selection lives in loadSpeedEvidence.
func speedOf(records []model.NodeDeepCheck) int {
	for _, r := range records {
		if r.SpeedKbps > 0 {
			return r.SpeedKbps
		}
	}
	return 0
}

func recs(lat, jit int, n int) []model.NodeDeepCheck {
	out := make([]model.NodeDeepCheck, n)
	for i := range out {
		out[i] = model.NodeDeepCheck{AvgLatencyMs: lat, JitterMs: jit}
	}
	return out
}

// Measured warm-connection values (2026-11-17): a good CF edge node sits around
// 330ms, an HKG entry around 490ms, and a degraded one past 1.2s.
func TestScoreSpreadsAcrossAnchors(t *testing.T) {
	score := func(lat, jit int) float64 {
		return computeScore(recs(lat, jit, 5), 0.7, 0.7, 0.3, 0.55, 0.3, 70, 1500, 400, curveLog, scoringSnap.Load(), speedOf(recs(lat, jit, 5)))
	}
	fast := score(330, 2)
	mid := score(490, 20)
	slow := score(900, 120)
	bad := score(1400, 300)

	if !(fast > mid && mid > slow && slow > bad) {
		t.Fatalf("scores not ordered: fast=%.3f mid=%.3f slow=%.3f bad=%.3f", fast, mid, slow, bad)
	}
	// Thresholds account for the speed multiplier: these records carry no speed
	// reading, so each score is the quality term scaled by mult(pool median).
	if fast < 0.70 {
		t.Errorf("330ms/2ms should clear the distribution gate, got %.3f", fast)
	}
	if bad > 0.5 {
		t.Errorf("1400ms/300ms should not reach grade B, got %.3f", bad)
	}
	if fast-bad < 0.20 {
		t.Errorf("spread too flat: fast=%.3f bad=%.3f", fast, bad)
	}
}

// A node that answers quickly but fails samples must not outrank a slower node
// that answers every time.
func TestTimeoutsArePenalised(t *testing.T) {
	steady := computeScore(recs(500, 20, 5), 0.7, 0.7, 0.3, 0.55, 0.3, 70, 1500, 400, curveLog, scoringSnap.Load(), speedOf(recs(500, 20, 5)))
	flaky := append(recs(300, 5, 3), recs(-1, -1, 2)...)
	got := computeScore(flaky, 0.7, 0.7, 0.3, 0.55, 0.3, 70, 1500, 400, curveLog, scoringSnap.Load(), speedOf(flaky))
	if got >= steady {
		t.Fatalf("flaky(2 timeouts)=%.3f should score below steady=%.3f", got, steady)
	}
}

func TestAnchorFallback(t *testing.T) {
	// Zero anchors must not divide by zero; defaults apply.
	got := computeScore(recs(330, 5, 5), 0.7, 0.7, 0.3, 0.55, 0.3, 70, 0, 0, curveLog, scoringSnap.Load(), speedOf(recs(330, 5, 5)))
	if math.IsNaN(got) || got <= 0 {
		t.Fatalf("zero anchors produced %v", got)
	}
}

// The speed anchor decides whether a measured throughput helps or hurts. At the
// old fixed 163840 kbps (20.48 MB/s) a 1.6 MB/s node earned 0.28 on the speed
// term and fell below the 0.70 distribution floor, while a 37 KB/s node kept its
// latency-only score and shipped. These cases pin the anchor to the pool's real
// scale: 1 MB/s is "good", 40 KB/s must not clear the floor.
func TestSpeedAnchorSeparatesUsableFromUnusable(t *testing.T) {
	base := func(kbps int) float64 {
		r := recs(330, 2, 5)
		r[0].SpeedKbps = kbps
		return computeScore(r, 0.7, 0.7, 0.3, 0.55, 0.3, 70, 1500, 400, curveLog, scoringSnap.Load(), speedOf(r))
	}
	unmeasured := computeScore(recs(330, 2, 5), 0.7, 0.7, 0.3, 0.55, 0.3, 70, 1500, 400, curveLog, scoringSnap.Load(), speedOf(recs(330, 2, 5)))
	fast := base(8000)   // 1 MB/s
	usable := base(4800) // 600 KB/s
	dead := base(320)    // 40 KB/s

	if fast < unmeasured {
		t.Errorf("1 MB/s scored %.3f, below the latency-only score %.3f", fast, unmeasured)
	}
	if !(fast > usable && usable > dead) {
		t.Errorf("anchor should order by throughput: fast=%.3f usable=%.3f dead=%.3f", fast, usable, dead)
	}
	if fast < 0.70 {
		t.Errorf("1 MB/s scored %.3f, below the 0.70 distribution floor", fast)
	}
	if dead >= 0.70 {
		t.Errorf("40 KB/s scored %.3f, at or above the 0.70 distribution floor", dead)
	}
}

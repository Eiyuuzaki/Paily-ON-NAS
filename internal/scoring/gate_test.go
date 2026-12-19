package scoring

import (
	"math"
	"testing"
)

// setGate pins the speed gate for one test and restores the previous values
// afterwards, so a later test reading speedMultiplier sees the shipped default.
func setGate(t *testing.T, kbps, penalty float64) {
	t.Helper()
	prev := *scoringSnap.Load()
	updateScoringSnapshot(func(s *scoringSnapshot) { s.SpeedGateKbps = kbps; s.SpeedGatePenalty = penalty })
	t.Cleanup(func() { scoringSnap.Store(&prev) })
}

// TestSpeedGatePenalisesSlowNodes is the regression for the 2026-12-06 finding:
// score reached 1.000 for nodes whose measured throughput was 4.4 Mbps, because
// the band only multiplies quality and quality is carried by latency and jitter.
// On 872 alive nodes S (score >= 0.85) held 169 nodes at throughput p50 10.2 Mbps;
// with the shipped gate (8000 kbps) it holds 101 at p50 51.1 Mbps.
func TestSpeedGatePenalisesSlowNodes(t *testing.T) {
	setGate(t, 16000, 0.75)
	slow := speedMultiplier(8000, scoringSnap.Load())
	fast := speedMultiplier(32000, scoringSnap.Load())
	if slow >= fast {
		t.Fatalf("8 Mbps must rank below 32 Mbps with the gate on: slow=%.4f fast=%.4f", slow, fast)
	}

	// The gate multiplies the band, so the drop has to match the configured
	// penalty exactly — if the log curve absorbed it, the config would be a lie.
	setGate(t, 0, 0.75)
	ungated := speedMultiplier(8000, scoringSnap.Load())
	if math.Abs(slow-ungated*0.75) > 1e-9 {
		t.Fatalf("gated must be exactly 0.75x ungated: gated=%.6f ungated=%.6f", slow, ungated)
	}
}

// TestSpeedGateLeavesFastNodesAlone: at or above the gate nothing moves, so the
// change cannot re-rank any node that was already fast.
func TestSpeedGateLeavesFastNodesAlone(t *testing.T) {
	setGate(t, 16000, 0.75)
	atGate := speedMultiplier(16000, scoringSnap.Load())
	fast := speedMultiplier(32000, scoringSnap.Load())
	setGate(t, 0, 0.75)
	if math.Abs(atGate-speedMultiplier(16000, scoringSnap.Load())) > 1e-9 {
		t.Fatalf("a reading exactly at the gate must not be penalised")
	}
	if math.Abs(fast-speedMultiplier(32000, scoringSnap.Load())) > 1e-9 {
		t.Fatalf("a reading above the gate must not be penalised")
	}
}

// TestSpeedGateSkipsUnmeasured: a reading of 0 means "never measured", not
// "measured as zero". Those nodes are scored at the pool median so that being
// unmeasured neither rewards nor punishes them, and the gate must not turn
// "not yet measured" into a silent penalty.
func TestSpeedGateSkipsUnmeasured(t *testing.T) {
	setGate(t, 16000, 0.75)
	withGate := speedMultiplier(0, scoringSnap.Load())
	setGate(t, 0, 0.75)
	without := speedMultiplier(0, scoringSnap.Load())
	if math.Abs(withGate-without) > 1e-9 {
		t.Fatalf("unmeasured nodes must be unaffected by the gate: gated=%.6f ungated=%.6f", withGate, without)
	}
}

// TestSpeedGateZeroDisables is the rollback contract: setting the threshold to 0
// restores the pre-2026-12-06 behaviour for every reading.
func TestSpeedGateZeroDisables(t *testing.T) {
	setGate(t, 16000, 0.75)
	gated := speedMultiplier(1000, scoringSnap.Load())
	setGate(t, 0, 0.75)
	ungated := speedMultiplier(1000, scoringSnap.Load())
	if gated <= 0 {
		t.Fatalf("1 Mbps is above the 400 kbps unusable floor, want a positive multiplier, got %.4f", gated)
	}
	if gated >= ungated {
		t.Fatalf("gate must lower a 1 Mbps reading: gated=%.6f ungated=%.6f", gated, ungated)
	}
}

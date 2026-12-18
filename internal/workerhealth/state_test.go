package workerhealth

import "testing"

// GPT-reviewed state machine (2026-11-18) plus the 2026-12-11 inconclusive-decay
// rule: a decisive round runs the reviewed transitions and resets the streak; an
// inconclusive round steps a latched non-healthy state toward healthy once
// InconclusiveDecayRounds (or the dwell TTL) is reached, so that a Worker whose
// control cohort stays too thin cannot be punished forever.
func TestTransitions(t *testing.T) {
	cases := []struct {
		name      string
		start     State
		kind      RoundKind
		consBad   int
		consGood  int
		consIncon int
		dwell     bool
		want      State
		wantBad   int
		wantGood  int
		wantIncon int
	}{
		// decisive transitions (behaviour unchanged, streak resets)
		{"healthy+bad->degraded", Healthy, RoundBad, 0, 0, 0, false, Degraded, 1, 0, 0},
		{"degraded+bad->open", Degraded, RoundBad, 1, 0, 0, false, Open, 0, 0, 0},
		{"degraded+normal->healthy", Degraded, RoundNormal, 1, 0, 0, false, Healthy, 0, 0, 0},
		{"degraded+good->healthy resets streak", Degraded, RoundGood, 1, 0, 1, false, Healthy, 0, 0, 0},
		{"open+good->half_open", Open, RoundGood, 0, 0, 0, false, HalfOpen, 0, 0, 0},
		{"open+normal->stays", Open, RoundNormal, 0, 0, 0, false, Open, 0, 0, 0},
		{"open+bad->stays", Open, RoundBad, 0, 0, 0, false, Open, 0, 0, 0},
		{"half_open+good first of two", HalfOpen, RoundGood, 0, 0, 0, false, HalfOpen, 0, 1, 0},
		{"half_open+bad->open", HalfOpen, RoundBad, 0, 1, 0, false, Open, 0, 0, 0},
		{"half_open+normal->resets", HalfOpen, RoundNormal, 0, 1, 0, false, HalfOpen, 0, 0, 0},
		// inconclusive decay: absent evidence must not sustain a punishment
		{"healthy+inconclusive stays healthy", Healthy, RoundInconclusive, 0, 0, 5, false, Healthy, 0, 0, 0},
		{"degraded+inconclusive streak 0->1 stays", Degraded, RoundInconclusive, 0, 0, 0, false, Degraded, 0, 0, 1},
		{"degraded+inconclusive round threshold->healthy", Degraded, RoundInconclusive, 0, 0, 1, false, Healthy, 0, 0, 0},
		{"degraded+inconclusive dwell expired->healthy", Degraded, RoundInconclusive, 0, 0, 0, true, Healthy, 0, 0, 0},
		{"open+inconclusive threshold->half_open", Open, RoundInconclusive, 0, 0, 1, false, HalfOpen, 0, 0, 0},
		{"half_open+inconclusive threshold->healthy", HalfOpen, RoundInconclusive, 0, 0, 1, false, Healthy, 0, 0, 0},
	}
	for _, c := range cases {
		got, bad, good, incon := Next(c.start, c.kind, c.consBad, c.consGood, c.consIncon, c.dwell)
		if got != c.want || bad != c.wantBad || good != c.wantGood || incon != c.wantIncon {
			t.Errorf("%s: got state=%s bad=%d good=%d incon=%d, want %s/%d/%d/%d",
				c.name, got, bad, good, incon, c.want, c.wantBad, c.wantGood, c.wantIncon)
		}
	}
}

// Classification thresholds calibrated on the 44-round replay.
func TestClassify(t *testing.T) {
	cases := []struct {
		cfMed   float64
		cfValid int
		cfTotal int
		air     int
		airN    int
		want    RoundKind
	}{
		{164, 30, 30, 137, 10, RoundGood},          // ratio 1.2-ish: 164/137=1.20 -> good
		{498, 30, 30, 337, 10, RoundNormal},        // ratio 1.48 -> normal
		{1203, 30, 30, 147, 10, RoundBad},          // ratio 8.2 -> bad
		{1500, 3, 30, 3, 3, RoundInconclusive},     // airport under-sampled
		{1500, 10, 30, 300, 10, RoundInconclusive}, // CF under-sampled
		{0, 0, 30, 3, 3, RoundBad},                 // every CF sample failed: decisive even with a thin airport
		{0, 0, 0, 300, 10, RoundInconclusive},      // no cohort rows at all: absent evidence
	}
	for _, c := range cases {
		got := Classify(float64(c.cfMed), c.cfValid, c.cfTotal, c.air, c.airN)
		if got != c.want {
			t.Errorf("Classify(cf=%v,valid=%d,total=%d,air=%d,airN=%d)=%s want %s",
				c.cfMed, c.cfValid, c.cfTotal, c.air, c.airN, got, c.want)
		}
	}
}

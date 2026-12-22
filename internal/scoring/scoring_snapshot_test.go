package scoring

import "testing"

// P1-A: a loadParams publishes one whole generation via one pointer swap — a
// reader must never see fields from two different generations mixed together.
func TestScoringSnapshotIsOneGeneration(t *testing.T) {
	prev := *scoringSnap.Load()
	t.Cleanup(func() { scoringSnap.Store(&prev) })

	a := scoringSnapshot{SpeedAnchorKbps: 1111, SpeedNeutralKbps: 2222, SpeedMultMin: 0.11,
		SpeedMultMax: 0.22, SpeedUnusableKbps: 3333, SpeedGateKbps: 4444, SpeedGatePenalty: 0.33,
		UnmeasuredCap: 0.44, JitterMedian: true}
	b := scoringSnapshot{SpeedAnchorKbps: 5555, SpeedNeutralKbps: 6666, SpeedMultMin: 0.55,
		SpeedMultMax: 0.66, SpeedUnusableKbps: 7777, SpeedGateKbps: 8888, SpeedGatePenalty: 0.77,
		UnmeasuredCap: 0.88, JitterMedian: false}
	scoringSnap.Store(&a)
	stop := make(chan struct{})
	done := make(chan struct{})
	// Cleanup runs in LIFO order: stop and join the writer before restoring the
	// caller's snapshot, including when a later assertion calls t.Fatal.
	t.Cleanup(func() {
		close(stop)
		<-done
	})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			scoringSnap.Store(&a)
			scoringSnap.Store(&b)
		}
	}()
	for i := 0; i < 20000; i++ {
		s := scoringSnap.Load()
		isA := s.SpeedAnchorKbps == 1111 && s.SpeedNeutralKbps == 2222 && s.SpeedMultMin == 0.11 &&
			s.SpeedMultMax == 0.22 && s.SpeedUnusableKbps == 3333 && s.SpeedGateKbps == 4444 &&
			s.SpeedGatePenalty == 0.33 && s.UnmeasuredCap == 0.44 && s.JitterMedian
		isB := s.SpeedAnchorKbps == 5555 && s.SpeedNeutralKbps == 6666 && s.SpeedMultMin == 0.55 &&
			s.SpeedMultMax == 0.66 && s.SpeedUnusableKbps == 7777 && s.SpeedGateKbps == 8888 &&
			s.SpeedGatePenalty == 0.77 && s.UnmeasuredCap == 0.88 && !s.JitterMedian
		if !isA && !isB {
			t.Fatalf("mixed scoring generation observed: %+v", *s)
		}
	}
}

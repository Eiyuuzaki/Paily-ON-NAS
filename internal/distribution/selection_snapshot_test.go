package distribution

import "testing"

// P1-A: a refresh publishes one whole generation via one pointer swap — a
// reader must never see fields from two different generations mixed together.
func TestSelectionSnapshotIsOneGeneration(t *testing.T) {
	t.Cleanup(func() {
		SetPerEgressCap(DefaultPerEgressMax)
		SetOtherMinScore(DefaultOtherMinScore)
		SetSelfBuiltMinScore(DefaultSelfBuiltMinScore)
		SetOtherFallbackMin(DefaultOtherFallbackMin)
		SetSameServerDedup(true)
	})
	genA := map[string]string{
		"distribute_per_egress_max": "7", "dist_other_min_score": "0.55",
		"dist_selfbuilt_min_score": "0.33", "dist_other_fallback_min": "0.22",
		"dist_dedupe_same_server": "0",
	}
	genB := map[string]string{
		"distribute_per_egress_max": "9", "dist_other_min_score": "0.60",
		"dist_selfbuilt_min_score": "0.40", "dist_other_fallback_min": "0.30",
		"dist_dedupe_same_server": "1",
	}
	applySelectionConfig(genA)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			applySelectionConfig(genA)
			applySelectionConfig(genB)
		}
	}()
	for i := 0; i < 20000; i++ {
		s := currentSelection()
		a := s.PerEgressCap == 7 && s.OtherMinScore == 0.55 && s.SelfBuiltMinScore == 0.33 && s.FallbackMin == 0.22 && !s.SameServerDedup
		b := s.PerEgressCap == 9 && s.OtherMinScore == 0.60 && s.SelfBuiltMinScore == 0.40 && s.FallbackMin == 0.30 && s.SameServerDedup
		if !a && !b {
			t.Fatalf("mixed selection generation observed: %+v", *s)
		}
	}
}

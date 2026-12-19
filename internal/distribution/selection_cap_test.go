package distribution

import (
	"math"
	"strconv"
	"testing"
)

func TestPerEgressCapClampsInt32Conversions(t *testing.T) {
	oversized, err := strconv.Atoi("3000000000")
	if err != nil {
		t.Skip("oversized cap requires a 64-bit int")
	}
	current := currentSelection()
	saved := selectionConfig{
		PerEgressCap:      current.PerEgressCap,
		OtherMinScore:     current.OtherMinScore,
		FallbackMin:       current.FallbackMin,
		SelfBuiltMinScore: current.SelfBuiltMinScore,
		SameServerDedup:   current.SameServerDedup,
	}
	t.Cleanup(func() { selectionCfg.Store(&saved) })

	tests := []struct {
		name  string
		value int
		want  int32
	}{
		{"negative", -1, 0},
		{"unlimited", 0, 0},
		{"ordinary", 7, 7},
		{"maximum", math.MaxInt32, math.MaxInt32},
		{"oversized", oversized, math.MaxInt32},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			SetPerEgressCap(tt.value)
			if got := currentSelection().PerEgressCap; got != tt.want {
				t.Fatalf("SetPerEgressCap(%d) = %d, want %d", tt.value, got, tt.want)
			}
			applySelectionConfig(map[string]string{
				"distribute_per_egress_max": strconv.Itoa(tt.value),
			})
			if got := currentSelection().PerEgressCap; got != tt.want {
				t.Fatalf("applySelectionConfig(%d) cap = %d, want %d", tt.value, got, tt.want)
			}
		})
	}
}

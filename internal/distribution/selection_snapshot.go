package distribution

import "sync/atomic"

// selectionConfig is one generation of the selector's tunables. It is
// published as a single atomic pointer so a request either sees the old
// generation or the new one — never a mix of two configs (P1-A: the old
// per-field atomics could interleave a half-applied refresh).
type selectionConfig struct {
	PerEgressCap      int32
	OtherMinScore     float64
	FallbackMin       float64
	SelfBuiltMinScore float64
	SameServerDedup   bool
}

var selectionCfg atomic.Pointer[selectionConfig]

func init() {
	selectionCfg.Store(&selectionConfig{
		PerEgressCap:      DefaultPerEgressMax,
		OtherMinScore:     DefaultOtherMinScore,
		FallbackMin:       DefaultOtherFallbackMin,
		SelfBuiltMinScore: DefaultSelfBuiltMinScore,
		SameServerDedup:   true,
	})
}

func currentSelection() *selectionConfig { return selectionCfg.Load() }

// updateSelectionConfig publishes a modified copy in one pointer swap.
func updateSelectionConfig(fn func(*selectionConfig)) {
	for {
		old := selectionCfg.Load()
		nw := *old
		fn(&nw)
		if selectionCfg.CompareAndSwap(old, &nw) {
			return
		}
	}
}

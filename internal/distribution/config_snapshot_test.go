package distribution

import "testing"

// The snapshot readers must behave exactly like the old per-row helpers they
// replaced: missing key or unparsable value falls back to the default.
func TestCfgReaders(t *testing.T) {
	values := map[string]string{
		"int":    "42",
		"float":  "0.35",
		"string": "hello",
		"bad":    "not-a-number",
		"blank":  "  ",
	}

	if got := cfgInt(values, "int", 7); got != 42 {
		t.Fatalf("cfgInt(int) = %d, want 42", got)
	}
	if got := cfgInt(values, "missing", 7); got != 7 {
		t.Fatalf("cfgInt(missing) = %d, want default 7", got)
	}
	if got := cfgInt(values, "bad", 7); got != 7 {
		t.Fatalf("cfgInt(bad) = %d, want default 7", got)
	}
	if got := cfgInt(values, "blank", 7); got != 7 {
		t.Fatalf("cfgInt(blank) = %d, want default 7", got)
	}
	if got := cfgFloat(values, "float", 0.7); got != 0.35 {
		t.Fatalf("cfgFloat(float) = %v, want 0.35", got)
	}
	if got := cfgFloat(values, "missing", 0.7); got != 0.7 {
		t.Fatalf("cfgFloat(missing) = %v, want default 0.7", got)
	}
	if got := cfgString(values, "string", "x"); got != "hello" {
		t.Fatalf("cfgString(string) = %q, want hello", got)
	}
	if got := cfgString(values, "missing", "x"); got != "x" {
		t.Fatalf("cfgString(missing) = %q, want default x", got)
	}
}

// applySelectionConfig is what publishes a refreshed snapshot into the selector's
// package state. It replaced a per-request Set* block, so it must actually apply.
func TestApplySelectionConfig(t *testing.T) {
	t.Cleanup(func() {
		SetPerEgressCap(DefaultPerEgressMax)
		SetOtherMinScore(DefaultOtherMinScore)
		SetSelfBuiltMinScore(DefaultSelfBuiltMinScore)
		SetOtherFallbackMin(DefaultOtherFallbackMin)
		SetSameServerDedup(true)
	})

	applySelectionConfig(map[string]string{
		"distribute_per_egress_max": "7",
		"dist_other_min_score":      "0.55",
		"dist_selfbuilt_min_score":  "0.33",
		"dist_other_fallback_min":   "0.22",
		"dist_dedupe_same_server":   "0",
	})

	if got := int(currentSelection().PerEgressCap); got != 7 {
		t.Fatalf("per-egress cap = %d, want 7", got)
	}
	if got := currentOtherMinScore(); got != 0.55 {
		t.Fatalf("other min score = %v, want 0.55", got)
	}
	if got := currentSelfBuiltMinScore(); got != 0.33 {
		t.Fatalf("self-built min score = %v, want 0.33", got)
	}
	if got := currentOtherFallbackMin(); got != 0.22 {
		t.Fatalf("other fallback min = %v, want 0.22", got)
	}
}

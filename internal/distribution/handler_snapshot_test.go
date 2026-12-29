package distribution

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
)

func TestBuildSelectionConfigClampsAndDefaults(t *testing.T) {
	sel := buildSelectionConfig(map[string]string{
		"distribute_per_egress_max": "-1",
		"dist_other_min_score":      "-0.2",
		"dist_selfbuilt_min_score":  "2",
		"dist_other_fallback_min":   "-0.3",
	})
	if sel.PerEgressCap != 0 {
		t.Errorf("PerEgressCap = %d, want 0", sel.PerEgressCap)
	}
	if sel.OtherMinScore != 0 {
		t.Errorf("OtherMinScore = %g, want 0", sel.OtherMinScore)
	}
	if sel.FallbackMin != 0 {
		t.Errorf("FallbackMin = %g, want 0", sel.FallbackMin)
	}
	if sel.SelfBuiltMinScore != 1 {
		t.Errorf("SelfBuiltMinScore = %g, want 1", sel.SelfBuiltMinScore)
	}
	if !sel.SameServerDedup {
		t.Error("SameServerDedup default = false, want true")
	}

	sel = buildSelectionConfig(map[string]string{
		"distribute_per_egress_max": "2147483648",
	})
	if sel.PerEgressCap != math.MaxInt32 {
		t.Errorf("PerEgressCap = %d, want %d", sel.PerEgressCap, int32(math.MaxInt32))
	}
}

// The snapshot pair is the unit of publication: a fast-path reader must get
// the stored selector pointer that was built from the stored values, never a
// re-derived or newer generation (C-L31).
func TestConfigSnapshotReturnsStoredGeneration(t *testing.T) {
	values := map[string]string{
		"dist_other_min_score":      "0.81",
		"dist_other_fallback_min":   "0.42",
		"dist_selfbuilt_min_score":  "0.37",
		"distribute_per_egress_max": "9",
	}
	sel := buildSelectionConfig(values)
	h := &Handler{
		cfgValues: values,
		cfgSel:    sel,
		cfgExpire: time.Now().Add(time.Minute),
	}

	gotValues, gotSel, err := h.configSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if gotValues["dist_other_min_score"] != values["dist_other_min_score"] {
		t.Fatalf("values = %v, want generation values %v", gotValues, values)
	}
	if gotSel != sel {
		t.Fatal("snapshot did not return the stored selector pointer")
	}
	want := buildSelectionConfig(values)
	if *gotSel != *want {
		t.Fatalf("selector = %+v, want %+v", *gotSel, *want)
	}
}

// A refresh publishes values and selector as one generation: the returned
// selector is built from the returned values, becomes the stored pair, and
// the next fast-path read returns the same pointer (C-L31).
func TestConfigSnapshotRefreshPublishesMatchingGeneration(t *testing.T) {
	t.Cleanup(func() {
		SetPerEgressCap(DefaultPerEgressMax)
		SetOtherMinScore(DefaultOtherMinScore)
		SetSelfBuiltMinScore(DefaultSelfBuiltMinScore)
		SetOtherFallbackMin(DefaultOtherFallbackMin)
		SetSameServerDedup(true)
	})
	rows := []dbtest.Row{
		{"dist_other_min_score", "0.83"},
		{"dist_other_fallback_min", "0.41"},
		{"dist_selfbuilt_min_score", "0.38"},
		{"distribute_per_egress_max", "7"},
	}
	db := dbtest.Open(t, dbtest.Step{
		SQL:     "configs",
		Columns: "key value",
		Rows:    rows,
	})
	h := &Handler{
		db:        db,
		cfgValues: map[string]string{"dist_other_min_score": "0.2"},
		cfgSel:    buildSelectionConfig(map[string]string{"dist_other_min_score": "0.2"}),
		cfgExpire: time.Now().Add(-time.Second),
	}

	values, sel, err := h.configSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if values["dist_other_min_score"] != "0.83" {
		t.Fatalf("dist_other_min_score value = %q, want 0.83", values["dist_other_min_score"])
	}
	if sel.OtherMinScore != 0.83 {
		t.Fatalf("selector OtherMinScore = %g, want 0.83", sel.OtherMinScore)
	}
	if sel != h.cfgSel || sel != currentSelection() {
		t.Fatal("refreshed selector was not published as the stored generation")
	}

	_, fastSel, err := h.configSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if fastSel != sel {
		t.Fatal("fast path returned a different selector pointer")
	}
}

// Reaudit5 concurrency M3: while one request refreshes an expired snapshot,
// concurrent requests serve the previous generation instead of queueing
// behind the configs query.
func TestConfigSnapshotServesStaleDuringRefresh(t *testing.T) {
	t.Cleanup(func() {
		SetPerEgressCap(DefaultPerEgressMax)
		SetOtherMinScore(DefaultOtherMinScore)
		SetSelfBuiltMinScore(DefaultSelfBuiltMinScore)
		SetOtherFallbackMin(DefaultOtherFallbackMin)
		SetSameServerDedup(true)
	})
	entered := make(chan struct{})
	release := make(chan struct{})
	db := dbtest.Open(t, dbtest.Step{
		SQL:     "configs",
		Columns: "key value",
		Rows:    []dbtest.Row{{"dist_other_min_score", "0.83"}},
		Check: func(string) {
			close(entered)
			<-release
		},
	})
	stale := map[string]string{"dist_other_min_score": "0.2"}
	h := &Handler{
		db:        db,
		cfgValues: stale,
		cfgSel:    buildSelectionConfig(stale),
		cfgExpire: time.Now().Add(-time.Second),
	}
	claimer := make(chan error, 1)
	go func() {
		_, _, err := h.configSnapshot(context.Background())
		claimer <- err
	}()
	<-entered // claimer is inside the blocked query

	start := time.Now()
	values, _, err := h.configSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if values["dist_other_min_score"] != "0.2" {
		t.Fatalf("concurrent request got %v, want stale generation", values)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("concurrent request queued behind refresh for %v", elapsed)
	}
	close(release)
	if err := <-claimer; err != nil {
		t.Fatal(err)
	}
	values, _, err = h.configSnapshot(context.Background())
	if err != nil || values["dist_other_min_score"] != "0.83" {
		t.Fatalf("after refresh values = %v, err = %v", values, err)
	}
}

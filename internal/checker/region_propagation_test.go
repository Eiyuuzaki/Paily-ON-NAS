package checker

import (
	"github.com/google/uuid"
	"testing"
)

func TestGroupRegionObservationsUsesCurrentRegionAndSource(t *testing.T) {
	id := uuid.New()
	rows := []regionProbeRow{{ID: id, RawServer: "worker.example"}}
	got := groupRegionObservations(rows, map[uuid.UUID]string{id: "HK"}, map[uuid.UUID]string{id: "native_egress"})
	v := got.byServer["worker.example"]
	if v.region != "HK" || v.source != "native_egress" || v.conflict {
		t.Fatalf("unexpected observation: %+v", v)
	}
	if got.measured[id].region != "HK" || got.measured[id].source != "native_egress" {
		t.Fatalf("measured observation missing: %+v", got.measured[id])
	}
}

func TestGroupRegionObservationsMarksConflictingSiblingEvidence(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	rows := []regionProbeRow{{ID: a, RawServer: "worker.example"}, {ID: b, RawServer: "worker.example"}}
	got := groupRegionObservations(rows, map[uuid.UUID]string{a: "HK", b: "US"}, map[uuid.UUID]string{a: "native_egress", b: "native_egress"})
	if !got.byServer["worker.example"].conflict {
		t.Fatalf("expected conflicting path evidence, got %+v", got.byServer["worker.example"])
	}
	// A conflicted group still carries each node's own observation: the measured
	// writes happen individually, only sibling propagation is skipped.
	if got.measured[a].region != "HK" || got.measured[b].region != "US" {
		t.Fatalf("measured observations missing under conflict: %+v", got.measured)
	}
}

// The same region observed through different evidence kinds is agreement, not
// conflict: the group verdict keeps the strongest evidence's source label
// (round 2 finding N1).
func TestGroupRegionObservationsResolvesSameRegionByRank(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	rows := []regionProbeRow{{ID: a, RawServer: "worker.example"}, {ID: b, RawServer: "worker.example"}}
	got := groupRegionObservations(rows, map[uuid.UUID]string{a: "HK", b: "HK"},
		map[uuid.UUID]string{a: "native_egress", b: "entry_colo"})
	v := got.byServer["worker.example"]
	if v.conflict || v.region != "HK" || v.source != "entry_colo" {
		t.Fatalf("same-region observations must resolve by rank, got %+v", v)
	}
}

// regionSourceRank orders evidence by how directly it observes the exit.
// A weaker source must never overwrite a stronger one: on 2026-11-22 a single
// legacy_egress round (script lookup, no egress IP) replaced three consecutive
// native_egress rounds and relabelled a Hong Kong exit as US.
//
// entry_colo outranks native_egress since 2026-11-26: a Cloudflare Worker runs
// at the edge that accepted the connection, so the measured colo IS the exit,
// while GeoIP of the egress socket reports Cloudflare's 104.x pool as US (or
// CA) regardless of colo. Verified on a node whose cf-ray said TPE while
// native_egress had labelled it CA.
func TestRegionSourceRankOrdersEvidence(t *testing.T) {
	order := []string{"entry_colo", "native_egress", "legacy_egress", "inbound_mmdb"}
	for i := 1; i < len(order); i++ {
		if regionSourceRank(order[i-1]) <= regionSourceRank(order[i]) {
			t.Fatalf("%s should outrank %s", order[i-1], order[i])
		}
	}
	if regionSourceRank("unknown") != 0 || regionSourceRank("") != 0 {
		t.Fatal("unknown sources must rank lowest")
	}
}

func TestShouldReplaceRegionRejectsWeakerEvidence(t *testing.T) {
	cases := []struct {
		name          string
		current, next string
		want          bool
	}{
		{"native overrides nothing", "", "native_egress", true},
		{"native keeps native", "native_egress", "native_egress", true},
		{"legacy cannot beat native", "native_egress", "legacy_egress", false},
		{"inbound cannot beat entry colo", "entry_colo", "inbound_mmdb", false},
		{"legacy cannot beat entry colo", "entry_colo", "legacy_egress", false},
		{"native cannot beat entry colo", "entry_colo", "native_egress", false},
		{"entry colo beats native", "native_egress", "entry_colo", true},
		{"entry colo beats legacy", "legacy_egress", "entry_colo", true},
	}
	for _, c := range cases {
		if got := shouldReplaceRegion(c.current, c.next); got != c.want {
			t.Fatalf("%s: shouldReplaceRegion(%q,%q)=%v want %v", c.name, c.current, c.next, got, c.want)
		}
	}
}

func TestGroupRegionObservationsDefaultsMissingSourceToUnknown(t *testing.T) {
	id := uuid.New()
	rows := []regionProbeRow{{ID: id, RawServer: "worker.example"}}
	got := groupRegionObservations(rows, map[uuid.UUID]string{id: "US"}, nil)
	if got.byServer["worker.example"].source != "unknown" {
		t.Fatalf("want unknown source, got %+v", got.byServer["worker.example"])
	}
}

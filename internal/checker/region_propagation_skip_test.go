package checker

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

// entry_colo may only reach siblings that themselves dial a Cloudflare Worker.
//
// The colo is measured where a Worker terminated the request; only there does
// the edge equal the exit. A sibling whose SNI is an ordinary domain forwards
// on and leaves from somewhere else, so inheriting the verdict gives it a
// region it never demonstrated.
//
// Measured 2026-12-05: Altare-SG-NRT-XHTTP shared 43.206.13.49 with CF-TG3-NRT-07,
// inherited its JP verdict, and appeared as JP in the subscription while its
// real egress was 172.241.7.161 with cf-ray colo SIN.
func TestShouldPropagateToSiblings(t *testing.T) {
	cases := []struct {
		name             string
		source           string
		siblingDialsWork bool
		want             bool
	}{
		{"entry_colo to a Worker sibling", "entry_colo", true, true},
		{"entry_colo to a non-Worker sibling", "entry_colo", false, false},
		{"native_egress is exit-measured, always propagates", "native_egress", false, true},
		{"native_egress to a Worker sibling", "native_egress", true, true},
		{"legacy_egress always propagates", "legacy_egress", false, true},
		{"inbound_mmdb always propagates", "inbound_mmdb", false, true},
	}

	for _, c := range cases {
		if got := shouldPropagateToSiblings(c.source, c.siblingDialsWork); got != c.want {
			t.Errorf(
				"%s: shouldPropagateToSiblings(%q, %v) = %v, want %v",
				c.name,
				c.source,
				c.siblingDialsWork,
				got,
				c.want,
			)
		}
	}
}

func TestSiblingsForWriteRequiresCompleteBackendKey(t *testing.T) {
	target := regionBackendKey{
		RawServer: "203.0.113.10",
		SNI:       "a.example",
		Port:      443,
		Protocol:  "vless",
	}
	checkedAt := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	matching := uuid.New()
	differentSNI := uuid.New()
	differentPort := uuid.New()
	differentProtocol := uuid.New()

	rows := []siblingSNI{
		{
			ID:           matching,
			SNI:          "a.example",
			Port:         443,
			Protocol:     "vless",
			RegionSource: "unknown",
		},
		{
			ID:           differentSNI,
			SNI:          "b.example",
			Port:         443,
			Protocol:     "vless",
			RegionSource: "unknown",
		},
		{
			ID:           differentPort,
			SNI:          "a.example",
			Port:         8443,
			Protocol:     "vless",
			RegionSource: "unknown",
		},
		{
			ID:           differentProtocol,
			SNI:          "a.example",
			Port:         443,
			Protocol:     "trojan",
			RegionSource: "unknown",
		},
	}

	keep := siblingsForWrite("native_egress", target, checkedAt, rows)
	if len(keep) != 1 || keep[0] != matching {
		t.Fatalf("only the complete backend match may receive propagation: %v", keep)
	}
}

func TestSiblingsForWriteRejectsOlderEqualRankEvidence(t *testing.T) {
	target := regionBackendKey{
		RawServer: "203.0.113.10",
		SNI:       "worker.example",
		Port:      443,
		Protocol:  "vless",
	}
	currentAt := time.Date(2026, 12, 5, 10, 15, 0, 0, time.UTC)
	winnerAt := currentAt.Add(-time.Minute)
	id := uuid.New()

	rows := []siblingSNI{{
		ID:              id,
		SNI:             target.SNI,
		Port:            target.Port,
		Protocol:        target.Protocol,
		RegionSource:    "native_egress",
		RegionCheckedAt: &currentAt,
	}}

	keep := siblingsForWrite("native_egress", target, winnerAt, rows)
	if len(keep) != 0 {
		t.Fatalf("older equal-rank evidence must not overwrite newer state: %v", keep)
	}
}

func TestSiblingsForWriteAllowsNewerEqualRankEvidence(t *testing.T) {
	target := regionBackendKey{
		RawServer: "203.0.113.10",
		SNI:       "worker.example",
		Port:      443,
		Protocol:  "vless",
	}
	currentAt := time.Date(2026, 12, 5, 10, 15, 0, 0, time.UTC)
	winnerAt := currentAt.Add(time.Minute)
	id := uuid.New()

	rows := []siblingSNI{{
		ID:              id,
		SNI:             target.SNI,
		Port:            target.Port,
		Protocol:        target.Protocol,
		RegionSource:    "native_egress",
		RegionCheckedAt: &currentAt,
	}}

	keep := siblingsForWrite("native_egress", target, winnerAt, rows)
	if len(keep) != 1 || keep[0] != id {
		t.Fatalf("newer equal-rank evidence must be allowed: %v", keep)
	}
}

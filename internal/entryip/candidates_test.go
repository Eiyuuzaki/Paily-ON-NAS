package entryip

import (
	"strings"
	"testing"
)

// TestPrefixCandidatesShape pins the exact shape the sweep depends on. The whole
// value of this generator is "two addresses per /24, and only .0/.1": a uniform
// sample of the same prefixes found 46 HKG landers from 3000 probes while this
// shape found 613 from 8192 (2026-12-06), so a regression that changes the
// addresses silently costs ~5x the hit rate without failing anything else.
func TestPrefixCandidatesShape(t *testing.T) {
	got := PrefixCandidates()
	want := len(cfProbePrefixes) * 256 * 2
	if len(got) != want {
		t.Fatalf("want %d candidates, got %d", want, len(got))
	}
	seen := make(map[string]bool, len(got))
	for _, ip := range got {
		if seen[ip] {
			t.Fatalf("duplicate candidate %s", ip)
		}
		seen[ip] = true
		if !strings.HasSuffix(ip, ".0") && !strings.HasSuffix(ip, ".1") {
			t.Fatalf("candidate %s is neither .0 nor .1", ip)
		}
		// Exactly four octets, so a prefix that grew a third segment is caught.
		if n := strings.Count(ip, "."); n != 3 {
			t.Fatalf("candidate %s has %d dots, want 3", ip, n)
		}
	}
	// Both halves of the documented split must be present.
	if !seen["104.21.82.0"] || !seen["104.21.82.1"] {
		t.Fatalf("expected the 104.21.82 pair, the case the .0/.1 rule was derived from")
	}
}

func TestTargetColoSet(t *testing.T) {
	if s := targetColoSet(nil); len(s) != 1 || !s["HKG"] {
		t.Fatalf("empty list must mean HKG only, got %v", s)
	}
	if s := targetColoSet([]string{"hkg", " lax "}); len(s) != 2 || !s["HKG"] || !s["LAX"] {
		t.Fatalf("want HKG+LAX normalised, got %v", s)
	}
	// An all-blank list is the same as no list: do not end up with an empty set,
	// which would make every probe a miss and silently return zero survivors.
	if s := targetColoSet([]string{"", "   "}); len(s) != 1 || !s["HKG"] {
		t.Fatalf("blank entries must fall back to HKG, got %v", s)
	}
}

// TestRepresentativeIPKeepsDotZero guards the 2026-12-06 reversal: .0 used to be
// rejected as a network address, which threw away 306 of the 613 HKG landers the
// .0/.1 sweep found. .255 stays rejected.
func TestRepresentativeIPKeepsDotZero(t *testing.T) {
	if got := representativeIP("104.16.144.0"); got != "104.16.144.0" {
		t.Errorf(".0 must be probeable, got %q", got)
	}
	if got := representativeIP("104.16.144.255"); got != "" {
		t.Errorf(".255 must stay rejected, got %q", got)
	}
	if got := representativeIP("104.16.144.0/24"); got != "104.16.144.1" {
		t.Errorf("/24 must still expand to .1, got %q", got)
	}
	if got := representativeIP("203.0.113.7"); got != "203.0.113.7" {
		t.Errorf("plain IP passthrough broken, got %q", got)
	}
}

func TestFilterWorkerColoTargets(t *testing.T) {
	hosts := map[string]struct{}{
		"worker.example.com": {},
	}
	eps := []coloEndpoint{
		{IP: "203.0.113.10", Port: 17001, SNI: "relay.example.com"},
		{IP: "203.0.113.11", Port: 17001, SNI: "worker.example.com"},
		{IP: "203.0.113.12", Port: 17001, SNI: "dcf1.example.workers.dev"},
	}

	got := filterWorkerColoTargets(eps, hosts)
	if len(got) != 2 {
		t.Fatalf("want only the registered Worker endpoints, got %+v", got)
	}
	if got[0].SNI != "worker.example.com" || got[1].SNI != "dcf1.example.workers.dev" {
		t.Fatalf("unexpected colo targets: %+v", got)
	}
}

func TestFilterWorkerColoTargetsRequiresWorkerShape(t *testing.T) {
	hosts := map[string]struct{}{
		"worker.example.com": {},
	}
	eps := []coloEndpoint{
		{IP: "relay.example.com", Port: 17001, SNI: "worker.example.com"},
		{IP: "203.0.113.10", Port: 17001, SNI: ""},
	}

	if got := filterWorkerColoTargets(eps, hosts); len(got) != 0 {
		t.Fatalf("non-IP server or empty SNI must not be a colo target, got %+v", got)
	}
}

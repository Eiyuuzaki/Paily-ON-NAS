package checker

import (
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/naming"
	"github.com/google/uuid"
)

// One raw server, two siblings: a Worker node and a plain-domain node sharing
// the entry IP. This is the 2026-12-05 layout in which the plain node inherited
// its neighbour's entry colo and showed a region it never demonstrated.
func TestSiblingsForWriteKeepsOnlyWorkerDiallersForEntryColo(t *testing.T) {
	worker, plain := uuid.New(), uuid.New()
	rows := []siblingSNI{
		{ID: worker, SNI: "example.pages.dev"},
		{ID: plain, SNI: "relay.example.com"},
	}

	if got := siblingsForWrite("entry_colo", rows); len(got) != 1 || got[0] != worker {
		t.Fatalf("entry_colo must reach the Worker sibling only, got %v", got)
	}
	if got := siblingsForWrite("native_egress", rows); len(got) != 2 {
		t.Fatalf("exit-measured evidence reaches every sibling, got %v", got)
	}
}

// The gate has to agree with naming.IsCFWorkerHost, which lowercases and trims:
// a stored SNI in another case or with padding is still a Worker host.
func TestSiblingsForWriteAgreesWithIsCFWorkerHost(t *testing.T) {
	id := uuid.New()
	// workers.dev / notworkers.dev 是平台公共域名而非现役入口，保留它们才能测到
	// 「裸平台域名」与「无点分隔的后缀」两条边界。
	snis := []string{
		"Example.DCF1.Example.Workers.Dev", "  dcf1-example.pages.dev  ", "example.workers.dev",
		"workers.dev", "notworkers.dev", "notexample.dev",
		"pages.dev.example.com", "",
	}
	for _, sni := range snis {
		rows := []siblingSNI{{ID: id, SNI: sni}}
		got := len(siblingsForWrite("entry_colo", rows)) == 1
		if want := naming.IsCFWorkerHost(sni); got != want {
			t.Errorf("sni %q: eligible = %v, IsCFWorkerHost = %v", sni, got, want)
		}
	}
}

// A native observation corrects a sibling whose stored entry_colo predates the
// tightened gate: the label ranks zero when the sibling's SNI names none of our
// Workers (round 3 finding C1').
func TestSiblingsForWriteCorrectsInvalidEntryColoLabel(t *testing.T) {
	stale, valid := uuid.New(), uuid.New()
	rows := []siblingSNI{
		{ID: stale, SNI: "relay.example.com", RegionSource: "entry_colo"},
		{ID: valid, SNI: "example.pages.dev", RegionSource: "entry_colo"},
	}
	got := siblingsForWrite("native_egress", rows)
	if len(got) != 1 || got[0] != stale {
		t.Fatalf("native must correct the mislabelled sibling only, got %v", got)
	}
	// The valid Worker label still outranks native and is left alone.
}

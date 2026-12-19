package checker

import (
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/naming"
	"github.com/google/uuid"
)

var testWinnerAt = time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

// One raw server, two siblings: a Worker node and a plain-domain node sharing
// the entry IP. This is the 2026-12-05 layout in which the plain node inherited
// its neighbour's entry colo and showed a region it never demonstrated. Since
// audit 2-1 the plain node is excluded twice over: its SNI makes it a
// different backend key, and entry_colo additionally requires a Worker SNI.
func TestSiblingsForWriteKeepsOnlyWorkerDiallersForEntryColo(t *testing.T) {
	worker, plain := uuid.New(), uuid.New()
	target := regionBackendKey{RawServer: "203.0.113.10", SNI: "example.pages.dev", Port: 443, Protocol: "vless"}
	rows := []siblingSNI{
		{ID: worker, SNI: "example.pages.dev", Port: 443, Protocol: "vless"},
		{ID: plain, SNI: "relay.example.com", Port: 443, Protocol: "vless"},
	}

	if got := siblingsForWrite("entry_colo", target, testWinnerAt, rows); len(got) != 1 || got[0] != worker {
		t.Fatalf("entry_colo must reach the Worker sibling only, got %v", got)
	}
	// Exit-measured evidence reaches every sibling OF THE SAME BACKEND; the
	// plain node is a different backend and stays unmeasured until probed.
	if got := siblingsForWrite("native_egress", target, testWinnerAt, rows); len(got) != 1 || got[0] != worker {
		t.Fatalf("native_egress must stay within the backend key, got %v", got)
	}
}

// The gate has to agree with naming.IsCFWorkerHost, which lowercases and trims:
// a stored SNI in another case or with padding is still a Worker host, and the
// backend key normalizes the same way so case variants stay one backend.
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
		target := regionBackendKey{RawServer: "203.0.113.10", SNI: normalizeSNI(sni), Port: 443, Protocol: "vless"}
		rows := []siblingSNI{{ID: id, SNI: sni, Port: 443, Protocol: "vless"}}
		got := len(siblingsForWrite("entry_colo", target, testWinnerAt, rows)) == 1
		if want := naming.IsCFWorkerHost(sni); got != want {
			t.Errorf("sni %q: eligible = %v, IsCFWorkerHost = %v", sni, got, want)
		}
	}
}

// A native observation corrects a sibling whose stored entry_colo predates the
// tightened gate: the label ranks zero when the sibling's SNI names none of our
// Workers (round 3 finding C1'). The correction now arrives via a measurement
// of the sibling's own backend.
func TestSiblingsForWriteCorrectsInvalidEntryColoLabel(t *testing.T) {
	stale, valid := uuid.New(), uuid.New()
	plainTarget := regionBackendKey{RawServer: "203.0.113.10", SNI: "relay.example.com", Port: 443, Protocol: "vless"}
	rows := []siblingSNI{
		{ID: stale, SNI: "relay.example.com", Port: 443, Protocol: "vless", RegionSource: "entry_colo"},
		{ID: valid, SNI: "example.pages.dev", Port: 443, Protocol: "vless", RegionSource: "entry_colo"},
	}
	got := siblingsForWrite("native_egress", plainTarget, testWinnerAt, rows)
	if len(got) != 1 || got[0] != stale {
		t.Fatalf("native must correct the mislabelled sibling only, got %v", got)
	}
	// The valid Worker label still outranks native and is left alone: a native
	// verdict for the Worker backend does not displace its entry_colo.
	workerTarget := regionBackendKey{RawServer: "203.0.113.10", SNI: "example.pages.dev", Port: 443, Protocol: "vless"}
	if got := siblingsForWrite("native_egress", workerTarget, testWinnerAt, rows); len(got) != 0 {
		t.Fatalf("valid entry_colo must outrank native, got %v", got)
	}
}

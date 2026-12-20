package node

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
)

// B1-2: the dispatch-time guard must catch a hostname whose answer flips
// from public (ingest) to reserved (dial time) — the rebinding window the
// ingest-only check left open. The resolver is stubbed; no real DNS.
func TestReservedHostClassesRebinding(t *testing.T) {
	original := lookupHost
	t.Cleanup(func() { lookupHost = original })

	var rebindCalls atomic.Int32
	lookupHost = func(_ context.Context, host string) ([]string, error) {
		switch host {
		case "rebind.example":
			if rebindCalls.Add(1) == 1 {
				return []string{"8.8.8.8"}, nil
			}
			return []string{"127.0.0.1"}, nil
		case "mixed.example":
			return []string{"8.8.8.8", "10.0.0.1"}, nil
		case "error.example":
			return nil, errors.New("lookup failed")
		case "empty.example":
			return nil, nil
		case "public.example":
			return []string{"8.8.8.8"}, nil
		default:
			// Runs on a reservedHosts worker goroutine: Errorf (safe for
			// concurrent use), never Fatalf.
			t.Errorf("unexpected host lookup: %s", host)
			return nil, errors.New("unexpected host")
		}
	}

	ctx := context.Background()
	if got := ReservedHostClasses(ctx, []string{"rebind.example"}); got["rebind.example"] != "" {
		t.Fatalf("first public answer should pass, got %q", got["rebind.example"])
	}
	if got := ReservedHostClasses(ctx, []string{"rebind.example"}); got["rebind.example"] != "reserved" {
		t.Fatalf("second reserved answer should be rejected, got %q", got["rebind.example"])
	}

	got := ReservedHostClasses(ctx, []string{
		"mixed.example", "error.example", "empty.example", "public.example",
	})
	for host, want := range map[string]string{
		"mixed.example": "reserved",
		"error.example": "failed",
		"empty.example": "failed",
	} {
		if got[host] != want {
			t.Errorf("%s: got %q, want %q", host, got[host], want)
		}
	}
	if _, exists := got["public.example"]; exists {
		t.Errorf("public host should pass, got class %q", got["public.example"])
	}
}

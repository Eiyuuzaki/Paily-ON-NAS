package node

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestReservedHostsBatchDeadlineBoundsBlockedLookups(t *testing.T) {
	original := lookupHost
	t.Cleanup(func() { lookupHost = original })

	lookupHost = func(ctx context.Context, _ string) ([]string, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}

	const count = 3000 // below dnsMaxHosts so every host is attempted or timed out
	hosts := make([]string, count)
	for i := range hosts {
		hosts[i] = fmt.Sprintf("blocked-%d.example", i)
	}

	start := time.Now()
	got := reservedHostsWithTimeout(context.Background(), hosts, 200*time.Millisecond)
	elapsed := time.Since(start)
	if elapsed > 3*time.Second {
		t.Fatalf("DNS batch took %s, want well under worst-case serial %s", elapsed, count*dnsLookupTimeout)
	}
	if len(got) != count {
		t.Fatalf("classified map size = %d, want %d (no unguarded passes)", len(got), count)
	}
	for _, h := range hosts {
		if got[h] != "failed" {
			t.Fatalf("unfinished host %s class = %q, want failed", h, got[h])
		}
	}
}

func TestReservedHostsCapsDistinctLookupsAndMarksOverflowFailed(t *testing.T) {
	original := lookupHost
	t.Cleanup(func() { lookupHost = original })

	var mu sync.Mutex
	called := make(map[string]int)
	lookupHost = func(_ context.Context, host string) ([]string, error) {
		mu.Lock()
		called[host]++
		mu.Unlock()
		return []string{"8.8.8.8"}, nil
	}

	const total = dnsMaxHosts + 104
	hosts := make([]string, total)
	for i := range hosts {
		hosts[i] = fmt.Sprintf("cap-%d.example", i)
	}
	got := reservedHostsWithTimeout(context.Background(), hosts, 5*time.Second)

	mu.Lock()
	if len(called) != dnsMaxHosts {
		t.Fatalf("distinct lookup count = %d, want %d", len(called), dnsMaxHosts)
	}
	mu.Unlock()

	wantOverflow := make(map[string]bool, total-dnsMaxHosts)
	for _, h := range hosts[dnsMaxHosts:] {
		wantOverflow[h] = true
	}
	if len(got) != len(wantOverflow) {
		t.Fatalf("non-passing map size = %d, want %d overflow entries", len(got), len(wantOverflow))
	}
	for h, class := range got {
		if !wantOverflow[h] || class != "failed" {
			t.Fatalf("unexpected classification %s=%q", h, class)
		}
	}
}

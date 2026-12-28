package distribution

import (
	"context"
	"fmt"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

// A failing resolver must not hold prefetch for ceil(N/16)*3s: the batch
// deadline cuts it, and the candidate loops then fail open for the
// unresolved hosts instead of re-resolving them serially.
func TestPrefetchFamilyBatchDeadlineFailsOpen(t *testing.T) {
	original := lookupIP
	t.Cleanup(func() { lookupIP = original })

	var calls atomic.Int32
	lookupIP = func(ctx context.Context, _, _ string) ([]net.IP, error) {
		calls.Add(1)
		<-ctx.Done()
		return nil, ctx.Err()
	}

	servers := make([]string, 0, 40)
	for i := 0; i < 40; i++ {
		servers = append(servers, fmt.Sprintf("budget-deadline-%d.example", i))
	}
	start := time.Now()
	ctx := prefetchFamilyWithLimits(context.Background(), servers, 150*time.Millisecond, familyPrefetchMaxHosts)
	elapsed := time.Since(start)
	if elapsed > 2*time.Second {
		t.Fatalf("prefetch took %v, want the 150ms batch deadline to bound it", elapsed)
	}
	exhausted, _ := ctx.Value(familyBudgetKey{}).(map[string]struct{})
	if len(exhausted) == 0 {
		t.Fatal("no budget-exhausted hosts recorded after deadline")
	}
	// The loops that follow must not touch the resolver again for these
	// hosts, and must fail open (node kept, not reserved).
	before := calls.Load()
	for _, host := range servers {
		if resolvesToReserved(ctx, host) {
			t.Fatalf("%s judged reserved on a failed lookup", host)
		}
		if !reachableByFamily(ctx, host) {
			t.Fatalf("%s judged IPv4-unreachable on a failed lookup", host)
		}
	}
	if got := calls.Load(); got != before {
		t.Fatalf("candidate loops re-resolved %d hosts after the batch deadline", got-before)
	}
}

// Hosts beyond the per-batch cap are not resolved at all, and fail open
// through the exhausted set rather than serially in the candidate loops.
func TestPrefetchFamilyHostCapFailsOpen(t *testing.T) {
	original := lookupIP
	t.Cleanup(func() { lookupIP = original })

	var calls atomic.Int32
	lookupIP = func(_ context.Context, _, _ string) ([]net.IP, error) {
		calls.Add(1)
		return []net.IP{net.ParseIP("8.8.8.8")}, nil
	}

	servers := make([]string, 0, 10)
	for i := 0; i < 10; i++ {
		servers = append(servers, fmt.Sprintf("budget-cap-%d.example", i))
	}
	ctx := prefetchFamilyWithLimits(context.Background(), servers, time.Minute, 3)
	if got := calls.Load(); got != 3 {
		t.Fatalf("resolver called %d times, want the cap of 3", got)
	}
	exhausted, _ := ctx.Value(familyBudgetKey{}).(map[string]struct{})
	if len(exhausted) != 7 {
		t.Fatalf("exhausted set has %d hosts, want the 7 beyond the cap", len(exhausted))
	}
	for _, host := range servers[3:] {
		if _, ok := exhausted[host]; !ok {
			t.Fatalf("%s beyond the cap missing from exhausted set", host)
		}
		if resolvesToReserved(ctx, host) || !reachableByFamily(ctx, host) {
			t.Fatalf("%s beyond the cap did not fail open", host)
		}
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("candidate loops re-resolved beyond-cap hosts: %d calls", got)
	}
}

// Fresh cache entries do not consume the host cap: a warm pool larger
// than the cap must still resolve its uncached tail.
func TestPrefetchFamilyCachedHostsDoNotEatCap(t *testing.T) {
	original := lookupIP
	t.Cleanup(func() { lookupIP = original })

	var calls atomic.Int32
	lookupIP = func(_ context.Context, _, _ string) ([]net.IP, error) {
		calls.Add(1)
		return []net.IP{net.ParseIP("8.8.8.8")}, nil
	}

	var servers []string
	for i := 0; i < 5; i++ {
		host := fmt.Sprintf("budget-warm-%d.example", i)
		if _, err := lookupFamily(context.Background(), host); err != nil {
			t.Fatal(err)
		}
		servers = append(servers, host)
	}
	for i := 0; i < 3; i++ {
		servers = append(servers, fmt.Sprintf("budget-cold-%d.example", i))
	}
	before := calls.Load()
	ctx := prefetchFamilyWithLimits(context.Background(), servers, time.Minute, 3)
	if got := calls.Load() - before; got != 3 {
		t.Fatalf("prefetch resolved %d hosts, want the 3 uncached ones", got)
	}
	if exhausted, _ := ctx.Value(familyBudgetKey{}).(map[string]struct{}); len(exhausted) != 0 {
		t.Fatalf("exhausted set = %v, want empty when the cap covered every uncached host", exhausted)
	}
}

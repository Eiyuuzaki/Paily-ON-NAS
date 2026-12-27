package distribution

import (
	"context"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Concurrent lookups of one host share a single resolver call.
func TestLookupFamilySingleflight(t *testing.T) {
	original := lookupIP
	t.Cleanup(func() { lookupIP = original })

	var calls atomic.Int32
	release := make(chan struct{})
	lookupIP = func(ctx context.Context, _, _ string) ([]net.IP, error) {
		calls.Add(1)
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return []net.IP{net.ParseIP("8.8.8.8")}, nil
	}

	const host = "singleflight.example"
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = lookupFamily(context.Background(), host)
		}(i)
	}
	// Let every goroutine pile onto the in-flight call, then release it.
	time.Sleep(100 * time.Millisecond)
	close(release)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("waiter %d: %v", i, err)
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("resolver called %d times, want 1 (singleflight)", got)
	}
}

// Prefetch resolves distinct hosts in parallel with bounded concurrency,
// dedupes repeats, and skips IP literals.
func TestPrefetchFamilyParallelBoundedDeduped(t *testing.T) {
	original := lookupIP
	t.Cleanup(func() { lookupIP = original })

	var calls atomic.Int32
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	lookupIP = func(_ context.Context, _, _ string) ([]net.IP, error) {
		calls.Add(1)
		cur := inFlight.Add(1)
		for {
			seen := maxInFlight.Load()
			if cur <= seen || maxInFlight.CompareAndSwap(seen, cur) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		inFlight.Add(-1)
		return []net.IP{net.ParseIP("8.8.8.8")}, nil
	}

	servers := []string{"8.8.8.8", "", "2001:db8::1"}
	for i := 0; i < 40; i++ {
		servers = append(servers, fmt.Sprintf("prefetch-%d.example", i))
		servers = append(servers, fmt.Sprintf("PREFETCH-%d.example.", i)) // duplicate spelling
	}
	start := time.Now()
	prefetchFamily(context.Background(), servers)
	elapsed := time.Since(start)

	if got := calls.Load(); got != 40 {
		t.Fatalf("resolver called %d times, want 40 distinct hosts", got)
	}
	if got := maxInFlight.Load(); got <= 1 || got > familyPrefetchWorkers {
		t.Fatalf("max concurrency %d, want 2..%d", got, familyPrefetchWorkers)
	}
	// Serial would take 40*20ms=800ms; bounded parallel must be far under.
	if elapsed > 400*time.Millisecond {
		t.Fatalf("prefetch took %v, want parallel well under serial 800ms", elapsed)
	}
	// Verdicts are cached for the loops that follow.
	if resolvesToReserved(context.Background(), "prefetch-0.example") {
		t.Fatal("prefetched public host judged reserved")
	}
	if got := calls.Load(); got != 40 {
		t.Fatalf("cached verdict re-resolved: %d calls", got)
	}
}

package main

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// reaudit4 storage M2: concurrent /health probes share one ping and the
// result is cached for the TTL instead of hitting the pool per request.
func TestHealthCheckerSingleflightAndCache(t *testing.T) {
	var pings atomic.Int32
	release := make(chan struct{})
	h := newHealthChecker(func(context.Context) error {
		pings.Add(1)
		<-release
		return errors.New("db down")
	})
	h.ttl = time.Minute

	const probes = 16
	var wg sync.WaitGroup
	errs := make([]error, probes)
	for i := range probes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = h.check(context.Background())
		}()
	}
	// Let every probe pile onto the single in-flight ping, then release.
	time.Sleep(100 * time.Millisecond)
	close(release)
	wg.Wait()
	if got := pings.Load(); got != 1 {
		t.Fatalf("ping called %d times for %d concurrent probes, want 1", got, probes)
	}
	for i, err := range errs {
		if err == nil {
			t.Fatalf("probe %d got nil error from failed ping", i)
		}
	}
	// Cached: further probes within the TTL do not ping again.
	if err := h.check(context.Background()); err == nil {
		t.Fatal("cached failure returned nil")
	}
	if got := pings.Load(); got != 1 {
		t.Fatalf("cached probe pinged again (%d total)", got)
	}
	// After expiry the next probe pings afresh.
	h.mu.Lock()
	h.expires = time.Now().Add(-time.Second)
	h.mu.Unlock()
	_ = h.check(context.Background())
	if got := pings.Load(); got != 2 {
		t.Fatalf("expired cache did not re-ping (%d total)", got)
	}
}

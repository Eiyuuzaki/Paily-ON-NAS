package distribution

import (
	"context"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"
)

func resetFamilyState(t *testing.T) {
	t.Helper()
	original := lookupIP
	familyMu.Lock()
	oldCache, oldOrder, oldCursor := familyCache, familyOrder, familyPrefetchCursor
	familyCache = map[string]familyEntry{}
	familyOrder = nil
	familyPrefetchCursor = 0
	familyMu.Unlock()
	t.Cleanup(func() {
		lookupIP = original
		familyMu.Lock()
		familyCache, familyOrder, familyPrefetchCursor = oldCache, oldOrder, oldCursor
		familyMu.Unlock()
	})
}

// Negative seeding is a subset operation under one lock: expired
// entries do not count as room, a cache full of fresh verdicts seeds
// nothing and loses nothing, and concurrent seeds cannot overflow.
func TestSeedFamilyNegativeCacheSubsetAndRoom(t *testing.T) {
	resetFamilyState(t)
	now := time.Now()

	// Cache full of expired entries: room is not zero.
	familyMu.Lock()
	for i := 0; i < familyMaxEntries; i++ {
		host := fmt.Sprintf("expired-%d.example", i)
		familyCache[host] = familyEntry{hasV4: true, started: now.Add(-2 * time.Hour), checked: now.Add(-2 * time.Hour)}
		familyOrder = append(familyOrder, host)
	}
	familyMu.Unlock()
	exhausted := map[string]struct{}{}
	for i := 0; i < 10; i++ {
		exhausted[fmt.Sprintf("seed-%d.example", i)] = struct{}{}
	}
	seedFamilyNegativeCache(exhausted, now)
	familyMu.Lock()
	seeded := 0
	for host := range exhausted {
		if ent, ok := familyCache[host]; ok && ent.failed {
			seeded++
		}
	}
	size := len(familyCache)
	familyMu.Unlock()
	if seeded != 10 || size != 10 {
		t.Fatalf("seeded %d/10, cache size %d; expired entries blocked seeding", seeded, size)
	}

	// Cache full of fresh verdicts: seed nothing, evict nothing.
	familyMu.Lock()
	familyCache = map[string]familyEntry{}
	familyOrder = nil
	for i := 0; i < familyMaxEntries; i++ {
		host := fmt.Sprintf("fresh-%d.example", i)
		familyCache[host] = familyEntry{hasV4: true, started: now, checked: now}
		familyOrder = append(familyOrder, host)
	}
	familyMu.Unlock()
	seedFamilyNegativeCache(exhausted, now)
	familyMu.Lock()
	size = len(familyCache)
	_, leaked := familyCache["seed-0.example"]
	familyMu.Unlock()
	if size != familyMaxEntries || leaked {
		t.Fatalf("seeding into fresh-full cache: size %d leaked %t", size, leaked)
	}

	// Concurrent seeds share one room calculation.
	familyMu.Lock()
	familyCache = map[string]familyEntry{"live.example": {reserved: true, started: now, checked: now}}
	familyOrder = []string{"live.example"}
	familyMu.Unlock()
	var wg sync.WaitGroup
	for g := 0; g < 2; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			set := map[string]struct{}{}
			for i := 0; i < 3000; i++ {
				set[fmt.Sprintf("conc-%d-%d.example", g, i)] = struct{}{}
			}
			seedFamilyNegativeCache(set, now)
		}(g)
	}
	wg.Wait()
	familyMu.Lock()
	size = len(familyCache)
	live, ok := familyCache["live.example"]
	familyMu.Unlock()
	if size > familyMaxEntries {
		t.Fatalf("concurrent seeding overflowed cache: %d > %d", size, familyMaxEntries)
	}
	if !ok || !live.reserved || live.failed {
		t.Fatalf("live verdict evicted by concurrent seeding: %+v", live)
	}
}

// Beyond the host cap the attempt window rotates, so the tail is
// resolved on a later round instead of failing open forever.
func TestPrefetchFamilyRotatesAttemptWindow(t *testing.T) {
	resetFamilyState(t)
	var mu sync.Mutex
	attempted := map[string]bool{}
	lookupIP = func(_ context.Context, _, host string) ([]net.IP, error) {
		mu.Lock()
		attempted[host] = true
		mu.Unlock()
		return []net.IP{net.ParseIP("8.8.8.8")}, nil
	}
	var servers []string
	for i := 0; i < 10; i++ {
		servers = append(servers, fmt.Sprintf("rotate-%d.example", i))
	}
	prefetchFamilyWithLimits(context.Background(), servers, time.Minute, 3)
	mu.Lock()
	first := len(attempted)
	_, tailFirst := attempted["rotate-9.example"]
	mu.Unlock()
	if first != 3 || tailFirst {
		t.Fatalf("first round attempted %d hosts (tail %t), want 3 without tail", first, tailFirst)
	}
	// Simulate cache expiry between rounds; the cursor must carry over.
	for round := 0; round < 3; round++ {
		familyMu.Lock()
		familyCache = map[string]familyEntry{}
		familyOrder = nil
		familyMu.Unlock()
		prefetchFamilyWithLimits(context.Background(), servers, time.Minute, 3)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(attempted) != 10 {
		t.Fatalf("after rotation only %d/10 hosts ever attempted: %v", len(attempted), attempted)
	}
}

// A panicking resolver releases the singleflight: waiters get an error
// and the host is not wedged for later lookups.
func TestLookupFamilyLeaderPanicCleansInflight(t *testing.T) {
	resetFamilyState(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	lookupIP = func(_ context.Context, _, _ string) ([]net.IP, error) {
		close(entered)
		<-release
		panic("resolver boom")
	}
	leaderDone := make(chan any, 1)
	go func() {
		defer func() { leaderDone <- recover() }()
		_, _ = lookupFamily(context.Background(), "panic.example")
	}()
	<-entered
	waiterDone := make(chan error, 1)
	go func() {
		_, err := lookupFamily(context.Background(), "panic.example")
		waiterDone <- err
	}()
	// Give the waiter a chance to join the flight, then panic the leader.
	time.Sleep(50 * time.Millisecond)
	close(release)
	if r := <-leaderDone; r == nil {
		t.Fatal("leader panic was swallowed")
	}
	select {
	case err := <-waiterDone:
		if err == nil {
			t.Fatal("waiter released without error after leader panic")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiter wedged after leader panic")
	}
	familyMu.Lock()
	_, wedged := familyInflight["panic.example"]
	familyMu.Unlock()
	if wedged {
		t.Fatal("inflight entry left behind after leader panic")
	}
	lookupIP = func(_ context.Context, _, _ string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("8.8.8.8")}, nil
	}
	if ent, err := lookupFamily(context.Background(), "panic.example"); err != nil || !ent.hasV4 {
		t.Fatalf("lookup after panic = %+v, %v", ent, err)
	}
}

// A resolver that ignores ctx cannot hold prefetch past its deadline
// plus the drain grace.
func TestPrefetchFamilyWaitBoundedWhenResolverIgnoresCtx(t *testing.T) {
	resetFamilyState(t)
	release := make(chan struct{})
	lookupIP = func(_ context.Context, _, _ string) ([]net.IP, error) {
		<-release
		return []net.IP{net.ParseIP("8.8.8.8")}, nil
	}
	servers := []string{"stuck-0.example", "stuck-1.example"}
	start := time.Now()
	ctx := prefetchFamilyWithLimits(context.Background(), servers, 50*time.Millisecond, 10)
	elapsed := time.Since(start)
	close(release)
	if elapsed > 2*time.Second {
		t.Fatalf("prefetch held %v by ctx-ignoring resolver", elapsed)
	}
	if exhausted, _ := ctx.Value(familyBudgetKey{}).(map[string]struct{}); len(exhausted) != 2 {
		t.Fatalf("exhausted = %v, want both stuck hosts", exhausted)
	}
	// Let the abandoned workers finish before state restore; polling
	// under familyMu also establishes the happens-before edge the race
	// detector needs between their lookupIP read and cleanup's write.
	deadline := time.Now().Add(2 * time.Second)
	for {
		familyMu.Lock()
		pending := len(familyInflight)
		familyMu.Unlock()
		if pending == 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
}

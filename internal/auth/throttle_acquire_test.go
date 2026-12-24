package auth

import (
	"strconv"
	"testing"
	"time"
)

// Verify 9-S06: reservations are taken before validation, so the
// threshold-th concurrent attempt locks the key for the next one; a
// release (cancelled validation) hands the slot back; lockout expiry
// keeps the failure count instead of granting a fresh burst (R10).
func TestLoginThrottleAcquireReleaseDecay(t *testing.T) {
	th := newLoginThrottle()
	now := time.Now()
	var reservation uint64
	for i := 0; i < loginThrottleAfter; i++ {
		wait, id := th.acquire("k", now)
		if wait != 0 {
			t.Fatalf("acquire %d: wait=%v, want 0", i, wait)
		}
		reservation = id
	}
	if wait, _ := th.acquire("k", now); wait <= 0 {
		t.Fatalf("acquire past threshold: wait=%v, want >0", wait)
	}
	// A cancelled validation releases its reservation: after one release
	// the key is below the threshold again (until cleared).
	th.release("k", reservation)
	if wait, _ := th.acquire("k", now); wait != 0 {
		t.Fatalf("acquire after release: wait=%v, want 0", wait)
	}
	// Success clears everything.
	th.reset("k")
	if len(th.seen) != 0 {
		t.Fatalf("reset left %d entries", len(th.seen))
	}
	// Expiry: lock the key, jump past the backoff, one more
	// failure must re-lock immediately.
	for i := 0; i < loginThrottleAfter; i++ {
		th.acquire("k", now)
	}
	later := now.Add(loginThrottleMax + time.Second)
	if wait, _ := th.acquire("k", later); wait != 0 {
		t.Fatalf("acquire after expiry: wait=%v, want 0 (the decaying attempt itself)", wait)
	}
	if wait, _ := th.acquire("k", later); wait <= 0 {
		t.Fatalf("failure after expiry must re-lock: wait=%v", wait)
	}
}

// R10: re-locking after a lockout expires must grow the backoff
// (30s, 60s, 90s, ... capped), not repeat the first step forever.
func TestLoginThrottleBackoffGrowsAfterExpiry(t *testing.T) {
	th := newLoginThrottle()
	now := time.Now()
	for i := 0; i < loginThrottleAfter; i++ {
		th.acquire("k", now)
	}
	if wait, _ := th.acquire("k", now); wait <= 0 || wait > loginThrottleStep {
		t.Fatalf("first lockout wait=%v, want (0, %v]", wait, loginThrottleStep)
	}
	// Expire the first lockout; the next failure re-locks for 2 steps.
	t1 := now.Add(loginThrottleStep + time.Second)
	if wait, _ := th.acquire("k", t1); wait != 0 {
		t.Fatalf("acquire after first expiry: wait=%v, want 0", wait)
	}
	if wait, _ := th.acquire("k", t1); wait <= loginThrottleStep || wait > 2*loginThrottleStep {
		t.Fatalf("second lockout wait=%v, want (%v, %v]", wait, loginThrottleStep, 2*loginThrottleStep)
	}
	// Expire again; the next failure re-locks for 3 steps.
	t2 := t1.Add(2*loginThrottleStep + time.Second)
	if wait, _ := th.acquire("k", t2); wait != 0 {
		t.Fatalf("acquire after second expiry: wait=%v, want 0", wait)
	}
	if wait, _ := th.acquire("k", t2); wait <= 2*loginThrottleStep || wait > 3*loginThrottleStep {
		t.Fatalf("third lockout wait=%v, want (%v, %v]", wait, 2*loginThrottleStep, 3*loginThrottleStep)
	}
	// A cancelled reservation after a grown re-lock leaves no lock:
	// release the t2 reservation's successor state by expiring, taking
	// a reservation, releasing it, and confirming the next acquire is
	// allowed (and re-locks grown if it fails).
	t3 := t2.Add(3*loginThrottleStep + time.Second)
	wait, reservation := th.acquire("k", t3)
	if wait != 0 {
		t.Fatalf("acquire after third expiry: wait=%v, want 0", wait)
	}
	th.release("k", reservation)
	if wait, _ := th.acquire("k", t3); wait != 0 {
		t.Fatalf("acquire after release of grown re-lock: wait=%v, want 0", wait)
	}
	if wait, _ := th.acquire("k", t3); wait <= 3*loginThrottleStep {
		t.Fatalf("lockout after release+failure wait=%v, want > %v (still grown)", wait, 3*loginThrottleStep)
	}
}

func TestLoginThrottleReleaseClearsLockSetByAnotherReservation(t *testing.T) {
	th := newLoginThrottle()
	now := time.Unix(1700000000, 0)
	reservations := make([]uint64, loginThrottleAfter)

	for i := range reservations {
		wait, id := th.acquire("k", now)
		if wait != 0 {
			t.Fatalf("acquire %d: wait=%v, want 0", i, wait)
		}
		reservations[i] = id
	}

	th.settle("k", reservations[loginThrottleAfter-1])
	if wait, id := th.acquire("k", now); wait <= 0 || id != 0 {
		t.Fatalf("acquire while fifth failure lock is active: wait=%v, id=%d, want wait > 0 and no reservation", wait, id)
	}

	th.release("k", reservations[0])
	wait, id := th.acquire("k", now)
	if wait != 0 || id == 0 {
		t.Fatalf("acquire after release below threshold: wait=%v, id=%d, want wait 0 and reservation", wait, id)
	}

	th.settle("k", id)
	if wait, nextID := th.acquire("k", now); wait <= 0 || nextID != 0 {
		t.Fatalf("acquire after new failure: wait=%v, id=%d, want wait > 0 and no reservation", wait, nextID)
	}
}

func TestLoginThrottleCleanupKeepsReservedIdleEntry(t *testing.T) {
	th := newLoginThrottle()
	now := time.Now()
	reservation := uint64(1)
	th.seen["reserved"] = &loginThrottleEntry{
		until:        now.Add(-time.Second),
		reservations: map[uint64]struct{}{reservation: {}},
		lastActivity: now.Add(-loginThrottleIdle - time.Second),
	}
	for i := 0; i < loginThrottleMaxEntries-1; i++ {
		th.seen[strconv.Itoa(i)] = &loginThrottleEntry{lastActivity: now}
	}

	th.acquire("current", now)

	if _, ok := th.seen["reserved"]; !ok {
		t.Fatal("cleanup removed an entry with an unsettled reservation")
	}
}

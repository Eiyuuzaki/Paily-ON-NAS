package auth

import (
	"testing"
	"time"
)

// Verify 9-S06: reservations are taken before validation, so the
// threshold-th concurrent attempt locks the key for the next one; a
// release (cancelled validation) hands the slot back; lockout expiry
// decays to threshold-1 instead of granting a fresh burst.
func TestLoginThrottleAcquireReleaseDecay(t *testing.T) {
	th := newLoginThrottle()
	now := time.Now()
	for i := 0; i < loginThrottleAfter; i++ {
		if wait := th.acquire("k", now); wait != 0 {
			t.Fatalf("acquire %d: wait=%v, want 0", i, wait)
		}
	}
	if wait := th.acquire("k", now); wait <= 0 {
		t.Fatalf("acquire past threshold: wait=%v, want >0", wait)
	}
	// A cancelled validation releases its reservation: after one release
	// the key is below the threshold again (until cleared).
	th.release("k")
	if wait := th.acquire("k", now); wait != 0 {
		t.Fatalf("acquire after release: wait=%v, want 0", wait)
	}
	// Success clears everything.
	th.reset("k")
	if len(th.seen) != 0 {
		t.Fatalf("reset left %d entries", len(th.seen))
	}
	// Expiry decay: lock the key, jump past the backoff, one more
	// failure must re-lock immediately.
	for i := 0; i < loginThrottleAfter; i++ {
		th.acquire("k", now)
	}
	later := now.Add(loginThrottleMax + time.Second)
	if wait := th.acquire("k", later); wait != 0 {
		t.Fatalf("acquire after expiry: wait=%v, want 0 (the decaying attempt itself)", wait)
	}
	if wait := th.acquire("k", later); wait <= 0 {
		t.Fatalf("failure after expiry must re-lock: wait=%v", wait)
	}
}

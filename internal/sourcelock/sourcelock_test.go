package sourcelock

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestLockSerialisesSameSource(t *testing.T) {
	id := uuid.New()
	unlock := Lock(id)

	done := make(chan struct{})
	go func() {
		u2 := Lock(id)
		close(done)
		u2()
	}()
	select {
	case <-done:
		t.Fatal("second Lock returned while the first was still held")
	case <-time.After(50 * time.Millisecond):
	}
	unlock()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("second Lock never acquired after unlock")
	}

	// Different sources do not block each other.
	other := uuid.New()
	unlockOther := Lock(other)
	unlockOther()
}

// R10: entries are reclaimed once the last holder/waiter releases, so the
// registry does not retain one mutex per source ever locked.
func TestLockReclaimsEntryAfterUnlock(t *testing.T) {
	id := uuid.New()
	unlock := Lock(id)

	done := make(chan func(), 1)
	go func() { done <- Lock(id) }()
	// Give the waiter time to register its reference.
	time.Sleep(50 * time.Millisecond)
	registryMu.Lock()
	refs := 0
	if e, ok := locks[id]; ok {
		refs = e.refs
	}
	registryMu.Unlock()
	if refs != 2 {
		t.Fatalf("refs while held+waited = %d, want 2", refs)
	}

	unlock()
	unlock() // second call must not corrupt the refcount
	waiterUnlock := <-done
	registryMu.Lock()
	_, present := locks[id]
	registryMu.Unlock()
	if !present {
		t.Fatal("entry reclaimed while waiter still holds it")
	}
	waiterUnlock()
	registryMu.Lock()
	_, present = locks[id]
	registryMu.Unlock()
	if present {
		t.Fatal("entry retained after last unlock")
	}
}

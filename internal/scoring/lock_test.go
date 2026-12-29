package scoring

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

// Different nodes share no state, so one node's lock must never block another:
// the pool-wide mutex this replaced serialised the whole rescore behind one
// checker submission.
func TestLockNodeIsPerNode(t *testing.T) {
	s := &Service{}
	a, b := uuid.New(), uuid.New()

	unlockA := s.lockNode(a)
	defer unlockA()

	acquiredB := make(chan struct{})
	go func() {
		unlockB := s.lockNode(b)
		unlockB()
		close(acquiredB)
	}()

	select {
	case <-acquiredB:
	case <-time.After(2 * time.Second):
		t.Fatal("locking node A blocked node B")
	}
}

// Two tag rows of the same node must not interleave: each upsert is followed by
// an AVG over that node's tags.
func TestLockNodeSerialisesSameNode(t *testing.T) {
	s := &Service{}
	id := uuid.New()

	unlock := s.lockNode(id)

	acquired := make(chan struct{})
	go func() {
		second := s.lockNode(id)
		second()
		close(acquired)
	}()

	select {
	case <-acquired:
		t.Fatal("same-node lock was acquired twice concurrently")
	case <-time.After(100 * time.Millisecond):
	}

	unlock()
	select {
	case <-acquired:
	case <-time.After(2 * time.Second):
		t.Fatal("waiting goroutine never acquired the lock after release")
	}
}

// Reaudit5 concurrency L8: lock entries are reclaimed once the last holder
// releases, so the map does not grow by one entry per node ever scored.
func TestLockNodeReclaimsEntry(t *testing.T) {
	s := &Service{}
	id := uuid.New()
	unlock := s.lockNode(id)
	unlock()
	unlock() // idempotent: a double release must not corrupt the count
	s.nodeMu.Lock()
	n := len(s.nodeLocks)
	s.nodeMu.Unlock()
	if n != 0 {
		t.Fatalf("nodeLocks holds %d entries after release, want 0", n)
	}
}

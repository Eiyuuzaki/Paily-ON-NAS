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

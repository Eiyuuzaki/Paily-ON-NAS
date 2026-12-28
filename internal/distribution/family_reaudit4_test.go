package distribution

import (
	"context"
	"net"
	"testing"
	"time"
)

// reaudit4 backend M2: a panicking resolver inside a prefetch worker must
// not take the process down; prefetch returns and marks the host
// exhausted for this request.
func TestPrefetchFamilyWorkerPanicRecovered(t *testing.T) {
	resetFamilyState(t)
	lookupIP = func(_ context.Context, _, _ string) ([]net.IP, error) {
		panic("resolver boom")
	}
	ctx := prefetchFamilyWithLimits(context.Background(),
		[]string{"panic-prefetch.example"}, time.Minute, 10)
	if !familyBudgetExhausted(ctx, "panic-prefetch.example") {
		t.Fatal("panicking host not marked budget-exhausted after prefetch")
	}
}

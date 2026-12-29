package checker

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
)

// reaudit4 backend M1: a hostname shared by many nodes is pin-resolved
// once per dispatch, not once per node.
func TestDispatchPinResolvesSharedHostOnce(t *testing.T) {
	oldLookup := dispatchHostLookup
	defer func() { dispatchHostLookup = oldLookup }()
	var calls atomic.Int32
	dispatchHostLookup = func(_ context.Context, _ string) ([]string, error) {
		calls.Add(1)
		return []string{"93.184.216.34"}, nil
	}
	nodes := make([]model.Node, 50)
	for i := range nodes {
		nodes[i] = model.Node{Server: "shared.example"}
	}
	kept := dispatchableNodes(context.Background(), nodes,
		func(_ context.Context, _ []string) map[string]string { return nil })
	if len(kept) != 50 {
		t.Fatalf("kept %d nodes, want 50", len(kept))
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("pin lookup called %d times for one host, want 1", got)
	}
}

// reaudit4 backend M1: a slow-but-answering resolver fails closed at the
// per-lookup timeout instead of stalling dispatch (and the urgent lease).
func TestDispatchPinLookupTimeoutFailsClosed(t *testing.T) {
	oldLookup, oldTimeout := dispatchHostLookup, pinLookupTimeout
	defer func() { dispatchHostLookup, pinLookupTimeout = oldLookup, oldTimeout }()
	pinLookupTimeout = 50 * time.Millisecond
	dispatchHostLookup = func(ctx context.Context, _ string) ([]string, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	start := time.Now()
	kept := dispatchableNodes(context.Background(),
		[]model.Node{{Server: "slow.example"}},
		func(_ context.Context, _ []string) map[string]string { return nil })
	if len(kept) != 0 {
		t.Fatalf("slow pin kept %d nodes, want fail-closed drop", len(kept))
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("dispatch took %v, pin timeout not enforced", elapsed)
	}
}

func TestDispatchPinDiscardsResultAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ip, _, failed := pinDispatchHostWithLookup(ctx, "late.example", func(context.Context, string) ([]string, error) {
		cancel()
		return []string{net.IPv4(8, 8, 4, 4).String()}, nil
	})
	if !failed || ip != "" {
		t.Fatal("result received after cancellation")
	}
}

// A resolver that ignores ctx must not hold dispatch past the batch
// deadline; the host fails closed and the late worker is left to finish
// into the buffered results channel.
func TestDispatchPinStuckResolverBoundedByBatchDeadline(t *testing.T) {
	oldLookup, oldBatch := dispatchHostLookup, pinBatchTimeout
	defer func() { dispatchHostLookup, pinBatchTimeout = oldLookup, oldBatch }()
	pinBatchTimeout = 100 * time.Millisecond
	release := make(chan struct{})
	defer close(release)
	dispatchHostLookup = func(_ context.Context, _ string) ([]string, error) {
		<-release // ignores ctx entirely, like cgo getaddrinfo
		return []string{"93.184.216.34"}, nil
	}
	start := time.Now()
	kept := dispatchableNodes(context.Background(),
		[]model.Node{{Server: "stuck.example"}},
		func(_ context.Context, _ []string) map[string]string { return nil })
	if len(kept) != 0 {
		t.Fatalf("stuck pin kept %d nodes, want fail-closed drop", len(kept))
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("dispatch took %v, batch deadline not enforced", elapsed)
	}
}

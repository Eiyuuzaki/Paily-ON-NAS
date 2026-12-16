package cache

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRecoverSnapshotWithoutSecondTrigger(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &AliveCache{rebuildCh: make(chan struct{}, 1)}
	c.swap(map[string]*tagSubCache{})
	done := make(chan struct{})
	recovered := make(chan struct{})
	attempts := 0
	go func() {
		defer close(done)
		c.rebuildLoop(ctx, time.Millisecond, func(context.Context) error {
			attempts++
			if attempts == 1 {
				return errors.New("temporarily unavailable")
			}
			status := c.Status()
			if status.Version != 1 || status.Failures != 1 || !status.Stale {
				t.Errorf("bad stale state %+v", status)
			}
			c.swap(map[string]*tagSubCache{})
			close(recovered)
			return nil
		})
	}()
	c.TriggerRebuild(ctx)
	select {
	case <-recovered:
	case <-time.After(2 * time.Second):
		t.Fatal("no recovery without external trigger")
	}
	cancel()
	<-done
	got := c.Status()
	if got.Version != 2 || got.Failures != 0 || got.Stale || got.LastFailure == nil || got.LastSuccess == nil {
		t.Fatalf("bad recovered snapshot: %+v", got)
	}
	c.RecordGeneration("singbox", 0)
	old := c.Status()
	c.RecordGeneration("singbox", 3)
	if old.Subscriptions["singbox"].Entries != 0 || c.Status().Subscriptions["singbox"].Entries != 3 {
		t.Fatal("subscription snapshots alias each other")
	}
}

package scoring

import (
	"context"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
)

func TestFriendCRefreshRetrySuccessHookFiresExactlyOnce(t *testing.T) {
	db := dbtest.Open(t,
		dbtest.Step{SQL: "configs", Err: dbtest.ErrRead},
		dbtest.Step{SQL: "configs", Columns: "key value"},
		dbtest.Step{SQL: "SELECT DISTINCT d.node_id", Columns: "node_id checker_tag"},
	)

	svc := NewService(db)
	svc.retryBackoffBase = 5 * time.Millisecond
	hookFired := make(chan struct{}, 2)
	svc.SetRefreshRetrySuccessHook(func(context.Context) {
		hookFired <- struct{}{}
	})
	t.Cleanup(func() {
		svc.refreshMu.Lock()
		svc.cancelRefreshRetryLocked()
		svc.refreshMu.Unlock()
	})

	_, err := svc.RefreshAfterConfigChange(context.Background(), map[string]struct{}{
		"score_unmeasured_max": {},
	})
	if err == nil {
		t.Fatal("RefreshAfterConfigChange() returned nil, want an error")
	}

	select {
	case <-hookFired:
	case <-time.After(2 * time.Second):
		t.Fatal("refresh retry success hook did not fire")
	}

	select {
	case <-hookFired:
		t.Fatal("refresh retry success hook fired more than once")
	case <-time.After(150 * time.Millisecond):
	}
}

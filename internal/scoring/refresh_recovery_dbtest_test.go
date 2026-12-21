package scoring

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
)

// A refresh that fails mid-run must retain its change set so the next
// call completes the recompute instead of losing the failed rows, and
// the recovered run must persist the recomputed score exactly once.
func TestRefreshAfterConfigChangeRecoversAfterMidRunFailure(t *testing.T) {
	nodeID := uuid.New()
	now := time.Now()
	deepColumns := "id node_id checker_tag avg_latency_ms jitter_ms speed_kbps streaming_result metadata source checked_at"
	deepRow := dbtest.Row{1, nodeID.String(), "test", 40, 1, 200, "{}", "{}", "direct", now}

	steps := []dbtest.Step{
		// Round 1: params load, then the work-set query fails.
		{SQL: "configs", Columns: "key value"},
		{SQL: "SELECT DISTINCT d.node_id", Err: dbtest.ErrRead},
		// Round 2: params reload, work set, then one worker recompute.
		{SQL: "configs", Columns: "key value"},
		{SQL: "SELECT DISTINCT d.node_id", Columns: "node_id checker_tag",
			Rows: []dbtest.Row{{nodeID.String(), "test"}}},
		{SQL: `FROM "node_deep_checks"`, Columns: deepColumns, Rows: []dbtest.Row{deepRow}},
		{SQL: `FROM "node_deep_checks"`, Columns: deepColumns, Rows: []dbtest.Row{deepRow}},
		{SQL: "BEGIN", Write: true},
		{SQL: `FROM "nodes"`, Columns: "id", Rows: []dbtest.Row{{nodeID.String()}}},
		{SQL: `INSERT INTO "node_tag_scores"`, Write: true},
		{SQL: `FROM "node_tag_scores"`, Columns: "coalesce", Rows: []dbtest.Row{{0.73}}},
		{SQL: `FROM "node_deep_checks"`, Columns: deepColumns, Rows: []dbtest.Row{deepRow}},
		{SQL: `UPDATE "nodes"`, Write: true},
		{SQL: "COMMIT", Write: true},
	}
	db := dbtest.Open(t, steps...)
	svc := NewService(db)
	changed := map[string]struct{}{"score_curve": {}}

	updated, err := svc.RefreshAfterConfigChange(context.Background(), changed)
	if !errors.Is(err, dbtest.ErrRead) {
		t.Fatalf("first RefreshAfterConfigChange() error = %v, want injected failure", err)
	}
	if updated != 0 {
		t.Fatalf("first updated = %d, want 0", updated)
	}

	svc.refreshMu.Lock()
	if _, ok := svc.pendingChanged["score_curve"]; !ok || len(svc.pendingChanged) != 1 {
		svc.refreshMu.Unlock()
		t.Fatalf("pendingChanged after failure = %v, want the failed change set", svc.pendingChanged)
	}
	svc.refreshMu.Unlock()

	updated, err = svc.RefreshAfterConfigChange(context.Background(), nil)
	if err != nil {
		t.Fatalf("second RefreshAfterConfigChange() error = %v", err)
	}
	if updated != 1 {
		t.Fatalf("second updated = %d, want 1 successful node update", updated)
	}

	svc.refreshMu.Lock()
	pending := svc.pendingChanged
	svc.refreshMu.Unlock()
	if len(pending) != 0 {
		t.Fatalf("pendingChanged after recovery = %v, want empty", pending)
	}
}

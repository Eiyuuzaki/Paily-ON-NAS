package cache

import (
	"context"
	"errors"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/config"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
)

func TestRebuildKeepsPreviousSnapshotOnReadError(t *testing.T) {
	id := uuid.New()
	steps := []dbtest.Step{
		{SQL: "nodes", Columns: "id", Rows: []dbtest.Row{{id.String()}}},
		{SQL: "configs", Columns: "key value"},
		{SQL: "checker_runs", Columns: "id checker_tag"},
		{SQL: "node_tag_scores", Columns: "node_id"},
		{SQL: "node_initial_checks", Columns: "node_id"},
		{SQL: "node_deep_checks", Columns: "node_id"},
		{SQL: "node_sources", Columns: "node_id"},
		{SQL: "sponsors", Columns: "id"},
		{SQL: "configs", Columns: "key value"},
		{SQL: "node_hosts", Columns: "node_hosts"},
		{SQL: "SELECT value FROM configs", Columns: "value"},
		{SQL: "cf_accounts", Columns: "id"},
	}
	for i, query := range steps {
		t.Run(query.SQL, func(t *testing.T) {
			prefix := append([]dbtest.Step(nil), steps[:i]...)
			query.Err = dbtest.ErrRead
			script := append([]dbtest.Step{{SQL: "BEGIN", Write: true}}, prefix...)
			script = append(script, query, dbtest.Step{SQL: "ROLLBACK", Write: true})
			db := dbtest.Open(t, script...)
			old := &NodeCacheEntry{ID: id, Server: "previous"}
			c := &AliveCache{tags: map[string]*tagSubCache{"": {entries: map[uuid.UUID]*NodeCacheEntry{id: old}}}}
			if err := Rebuild(context.Background(), db, &config.Config{}, c); !errors.Is(err, dbtest.ErrRead) {
				t.Fatalf("lost rebuild error: %v", err)
			}
			// All() returns clones (audit 5-1), so identity is checked
			// by content, not pointer.
			if got := c.All(); len(got) != 1 || got[0].ID != id || got[0].Server != "previous" {
				t.Fatal("partially rebuilt cache replaced the previous snapshot")
			}
		})
	}
}

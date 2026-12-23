package node

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
)

func TestIncompleteReadDoesNotPruneMappings(t *testing.T) {
	// Stub DNS: example.com must pass the hostname guard for the scripted
	// DB steps to be reached; a fake-IP resolver answering 198.18.0.0/15
	// would classify it reserved and prune instead (R12).
	stubLookupHost(t, map[string][]string{"example.com": {"93.184.216.34"}}, nil)
	id := uuid.New()
	active := dbtest.Step{SQL: "sources", Columns: "status priority", Rows: []dbtest.Row{{"active", int64(1)}}}
	for name, steps := range map[string][]dbtest.Step{
		"missing source":      {{SQL: "sources", Columns: "status priority"}},
		"unreadable source":   {{SQL: "sources", Err: dbtest.ErrRead}},
		"quota lookup failed": {active, {SQL: "configs", Err: dbtest.ErrRead}},
		"hash lookup failed":  {active, {SQL: "configs", Columns: "key value"}, {SQL: "node_sources", Columns: "count", Rows: []dbtest.Row{{int64(0)}}}, {SQL: "archived_at", Err: dbtest.ErrRead}},
	} {
		t.Run(name, func(t *testing.T) {
			u := NewUpsertService(dbtest.Open(t, steps...))
			if err := u.UpsertFromFetchResult(context.Background(), id, uuid.Nil, true, []json.RawMessage{json.RawMessage(`{"type":"http","server":"example.com","port":443}`)}); err == nil {
				t.Fatal("unsafe snapshot treated as complete")
			}
		})
	}
}

func TestFailedOrphanCleanupRollsBackDetachment(t *testing.T) {
	src, node := uuid.New(), uuid.New()
	db := dbtest.Open(t, dbtest.Step{SQL: "BEGIN", Write: true}, dbtest.Step{SQL: "node_sources", Columns: "node_id source_id", Rows: []dbtest.Row{{node.String(), src.String()}}},
		dbtest.Step{SQL: "FOR UPDATE", Columns: "id", Rows: []dbtest.Row{{node.String()}}}, dbtest.Step{SQL: "node_sources", Write: true}, dbtest.Step{SQL: "DELETE FROM nodes", Write: true}, dbtest.Step{SQL: "node_initial_checks", Write: true, Err: dbtest.ErrRead}, dbtest.Step{SQL: "ROLLBACK", Write: true})
	if err := NewService(db).RemoveSourceMappings(context.Background(), src); !errors.Is(err, dbtest.ErrRead) {
		t.Fatalf("missing cleanup error: %v", err)
	}
}

func TestPruneMappingsKeepsArchivedOrphan(t *testing.T) {
	src, node := uuid.New(), uuid.New()
	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{
			SQL:     "node_sources",
			Columns: "node_id source_id",
			Rows:    []dbtest.Row{{node.String(), src.String()}},
		},
		dbtest.Step{SQL: "FOR UPDATE", Columns: "id", Rows: []dbtest.Row{{node.String()}}},
		dbtest.Step{SQL: "node_sources", Write: true},
		dbtest.Step{
			SQL:     "DELETE FROM nodes",
			Write:   true,
			NoMatch: true,
			Check: func(sql string) {
				if !strings.Contains(sql, "archived_at IS NULL") {
					t.Fatalf("orphan delete lacks archived guard: %s", sql)
				}
			},
		},
		dbtest.Step{SQL: "COMMIT", Write: true},
	)

	if err := NewService(db).RemoveSourceMappings(context.Background(), src); err != nil {
		t.Fatal(err)
	}
}

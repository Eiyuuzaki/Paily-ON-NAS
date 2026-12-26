package node

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// This pins the ErrDuplicatedKey batch route: a zero-row guard update falls
// through to an insert conflict, the archived node is skipped, and the batch
// continues. The db package tests separately pin SQLite raw conflict
// translation to ErrDuplicatedKey through TranslateError.
func TestUpsertBatchSkipsNodeRetiredDuringIngest(t *testing.T) {
	node1 := httpNodeRaw(t, "8.8.8.8", 443, "u1", "p1", "n1")
	node2 := httpNodeRaw(t, "8.8.8.8", 8443, "u2", "p2", "n2")

	var fields map[string]any
	if err := json.Unmarshal(node1, &fields); err != nil {
		t.Fatal(err)
	}
	hash1 := nodeHash(fields)

	id1 := uuid.New()
	srcID := uuid.New()

	db := dbtest.Open(t,
		dbtest.Step{SQL: "sources", Columns: "status priority", Rows: []dbtest.Row{{"active", int64(1)}}},
		dbtest.Step{SQL: "configs", Columns: "key value"},
		dbtest.Step{SQL: "node_initial_checks", Columns: "count", Rows: []dbtest.Row{{int64(0)}}},
		dbtest.Step{SQL: "is_archived", Columns: "hash is_archived", Rows: []dbtest.Row{{hash1, false}}},
		dbtest.Step{SQL: "NOT IN (SELECT node_id FROM node_sources", Columns: "server port n"},
		dbtest.Step{SQL: "protocol, count(*) as n", Columns: "protocol n"},
		// F04: sole-source reservation scan.
		dbtest.Step{SQL: "n.protocol", Columns: "hash server port protocol"},
		dbtest.Step{SQL: "ns.node_id", Columns: "node_id host"},
		dbtest.Step{SQL: "BEGIN", Write: true},
		activeSourceLockStep(t),
		dbtest.Step{SQL: "nodes", Columns: "id archived_at", Rows: []dbtest.Row{{id1.String(), nil}}},
		dbtest.Step{SQL: `UPDATE "nodes"`, Write: true, NoMatch: true},
		dbtest.Step{SQL: `INSERT INTO "nodes"`, Write: true, Err: gorm.ErrDuplicatedKey},
		dbtest.Step{SQL: "ROLLBACK", Write: true},
		dbtest.Step{SQL: "BEGIN", Write: true},
		activeSourceLockStep(t),
		dbtest.Step{SQL: "nodes", Columns: "id archived_at", Rows: []dbtest.Row{{id1.String(), time.Now()}}},
		dbtest.Step{SQL: "ROLLBACK", Write: true},
		dbtest.Step{SQL: "BEGIN", Write: true},
		activeSourceLockStep(t),
		dbtest.Step{SQL: "nodes", Columns: "id archived_at"},
		dbtest.Step{SQL: `INSERT INTO "nodes"`, Write: true},
		dbtest.Step{SQL: "node_sources", Write: true},
		dbtest.Step{SQL: "COMMIT", Write: true},
	)

	u := &UpsertService{db: db}
	if err := u.UpsertFromFetchResult(context.Background(), srcID, uuid.Nil, true, []json.RawMessage{node1, node2}); err != nil {
		t.Fatalf("UpsertFromFetchResult() error = %v, want nil", err)
	}
}

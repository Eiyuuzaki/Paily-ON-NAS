package node

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
)

// Round 4 P0-2 / F2: a source that turns from normal into all-reserved-address
// junk must have its old mappings pruned, not left in place forever by a bare
// error return.
func TestAllReservedSnapshotPrunesOldMappings(t *testing.T) {
	src, node := uuid.New(), uuid.New()
	db := dbtest.Open(t,
		dbtest.Step{SQL: "sources", Columns: "status priority", Rows: []dbtest.Row{{"active", int64(1)}}},
		dbtest.Step{SQL: "BEGIN", Write: true},
		// F01: versioned removal locks the source row first.
		dbtest.Step{SQL: "sources", Columns: "status content_hash", Rows: []dbtest.Row{{"active", ""}}},
		dbtest.Step{SQL: "node_sources", Columns: "node_id source_id", Rows: []dbtest.Row{{node.String(), src.String()}}},
		dbtest.Step{SQL: "FOR UPDATE", Columns: "id", Rows: []dbtest.Row{{node.String()}}},
		dbtest.Step{SQL: `DELETE FROM "node_sources"`, Write: true},
		dbtest.Step{SQL: "DELETE FROM nodes", Write: true},
		dbtest.Step{SQL: "node_initial_checks", Write: true},
		dbtest.Step{SQL: "node_deep_checks", Write: true},
		dbtest.Step{SQL: "node_tag_scores", Write: true},
		dbtest.Step{SQL: "node_time_health", Write: true},
		dbtest.Step{SQL: "urgent_checks", Write: true},
		dbtest.Step{SQL: "COMMIT", Write: true},
	)
	err := NewUpsertService(db).UpsertFromFetchResult(context.Background(), src, uuid.Nil, true,
		[]json.RawMessage{json.RawMessage(`{"type":"http","server":"127.0.0.1","port":443}`)})
	if err != nil {
		t.Fatalf("all-reserved snapshot should prune old mappings and succeed: %v", err)
	}
}

// A DNS-failure class snapshot is transient: the old mappings stay and the
// call reports the snapshot as unusable.
func TestDNSFailedSnapshotKeepsOldMappings(t *testing.T) {
	// Stub DNS: a wildcard/fake-IP resolver may answer .invalid names
	// with a reserved-range address, turning "failed" into "reserved"
	// and pruning (R12).
	stubLookupHost(t, nil, map[string]bool{"no-such-host.invalid": true})
	src := uuid.New()
	db := dbtest.Open(t,
		dbtest.Step{SQL: "sources", Columns: "status priority", Rows: []dbtest.Row{{"active", int64(1)}}},
	)
	err := NewUpsertService(db).UpsertFromFetchResult(context.Background(), src, uuid.Nil, true,
		[]json.RawMessage{json.RawMessage(`{"type":"http","server":"no-such-host.invalid","port":443}`)})
	if err == nil {
		t.Fatal("all-DNS-failed snapshot must surface as an error (old mappings kept)")
	}
}

func TestMixedReservedAndIncompleteSnapshotDoesNotPruneOldMappings(t *testing.T) {
	src := uuid.New()
	db := dbtest.Open(t,
		dbtest.Step{SQL: "sources", Columns: "status priority", Rows: []dbtest.Row{{"active", int64(1)}}},
	)
	err := NewUpsertService(db).UpsertFromFetchResult(context.Background(), src, uuid.Nil, true,
		[]json.RawMessage{
			json.RawMessage(`{"type":"http","server":"127.0.0.1","port":443}`),
			json.RawMessage(`{}`),
		})
	if err == nil {
		t.Fatal("mixed reserved and incomplete snapshot must return a no-usable-entries error")
	}
	if got := err.Error(); got != "node upsert: no usable entries in non-empty snapshot" {
		t.Fatalf("unexpected error: %q", got)
	}
}

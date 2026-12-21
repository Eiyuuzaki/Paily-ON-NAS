package checkqueue

import (
	"errors"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func startQueue() []dbtest.Step {
	return []dbtest.Step{{SQL: "BEGIN", Write: true}, {SQL: "pg_advisory_xact_lock", Write: true}}
}

func TestEnqueueKeepsOutstandingClaims(t *testing.T) {
	first, second := id(1), id(2)
	db := dbtest.Open(t, append(startQueue(),
		dbtest.Step{SQL: "urgent_checks", Columns: "node_id", Rows: []dbtest.Row{{first.String()}}},
		// first is already queued (an outstanding claim): the re-request bumps
		// its version instead of being dropped (round 3 finding M1).
		dbtest.Step{SQL: "UPDATE \"urgent_checks\"", Write: true},
		dbtest.Step{SQL: "INSERT INTO", Write: true}, dbtest.Step{SQL: "COMMIT", Write: true})...)
	added, total, err := Enqueue(db, []uuid.UUID{first, second})
	if err != nil || added != 1 || total != 2 {
		t.Fatalf("merged queue: %v %v %v", added, total, err)
	}
}

func TestSameClaimAfterDroppedResponse(t *testing.T) {
	node, run := id(1), id(2)
	db := dbtest.Open(t, append(startQueue(),
		// The lease comparison binds a Go time (R3-01), so Args is left
		// unchecked: its value is the wall clock at call time.
		dbtest.Step{SQL: "lease_until >", Columns: "node_id", Rows: []dbtest.Row{{node.String()}}},
		// Retry drops held rows whose node died after the claim (audit 1-11).
		dbtest.Step{SQL: "DELETE FROM urgent_checks", Write: true},
		dbtest.Step{SQL: "nodes", Columns: "id", Rows: []dbtest.Row{{node.String()}}}, dbtest.Step{SQL: "COMMIT", Write: true})...)
	got, err := Claim(db, "one", run, time.Minute)
	if err != nil || len(got) != 1 || got[0].ID != node {
		t.Fatalf("lost retried claim: %v", err)
	}
}

func TestExpiredOrReplacedLeaseCannotAcknowledge(t *testing.T) {
	node, run := id(1), id(2)
	db := dbtest.Open(t, append(startQueue(),
		dbtest.Step{SQL: "lease_until >", Write: true, NoMatch: true},
		// The version-aware delete matched nothing; the lease check counts rows
		// still held by this run before refusing.
		dbtest.Step{SQL: "count(*)", Columns: "count", Rows: []dbtest.Row{{int64(0)}}},
		dbtest.Step{SQL: "ROLLBACK", Write: true})...)
	err := db.Transaction(func(tx *gorm.DB) error { return Acknowledge(tx, "one", run, []uuid.UUID{node}) })
	if !errors.Is(err, ErrLease) {
		t.Fatalf("revoked lease accepted: %v", err)
	}
}

func TestMigrationLeavesLegacyWorkOnFailure(t *testing.T) {
	db := dbtest.Open(t, append(startQueue(), dbtest.Step{SQL: "configs", Columns: "key value", Rows: []dbtest.Row{{Key, id(3).String()}}}, dbtest.Step{SQL: "INSERT INTO", Write: true, Err: dbtest.ErrRead}, dbtest.Step{SQL: "ROLLBACK", Write: true})...)
	if !errors.Is(ImportPending(db), dbtest.ErrRead) {
		t.Fatal("migration failure ignored")
	}
}

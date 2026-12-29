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
		dbtest.Step{SQL: "DELETE FROM urgent_checks", Write: true},
		dbtest.Step{SQL: "nodes", Columns: "id", Rows: []dbtest.Row{{first.String()}, {second.String()}}},
		dbtest.Step{SQL: "urgent_checks", Columns: "node_id", Rows: []dbtest.Row{{first.String()}}},
		// first is already queued (an outstanding claim): the re-request bumps
		// its version instead of being dropped (round 3 finding M1).
		dbtest.Step{SQL: "UPDATE \"urgent_checks\"", Write: true},
		dbtest.Step{SQL: "INSERT INTO", Write: true},
		dbtest.Step{SQL: "count(*)", Columns: "count", Rows: []dbtest.Row{{int64(1)}}},
		dbtest.Step{SQL: "COMMIT", Write: true})...)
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
	for _, stage := range []string{"read", "active", "insert"} {
		t.Run(stage, func(t *testing.T) {
			steps := append(startQueue(), dbtest.Step{SQL: "configs", Columns: "key value", Rows: []dbtest.Row{{Key, id(3).String()}}})
			// Import prunes unleased dead rows before merging (reaudit4).
			steps = append(steps, dbtest.Step{SQL: "DELETE FROM urgent_checks", Write: true})
			steps = append(steps, dbtest.Step{SQL: "urgent_checks", Columns: "node_id"})
			if stage != "read" {
				steps = append(steps, dbtest.Step{SQL: "nodes", Columns: "id", Rows: []dbtest.Row{{id(3).String()}}})
			}
			if stage == "insert" {
				steps = append(steps, dbtest.Step{SQL: "INSERT INTO", Write: true})
			}
			steps[len(steps)-1].Err = dbtest.ErrRead
			db := dbtest.Open(t, append(steps, dbtest.Step{SQL: "ROLLBACK", Write: true})...)
			if !errors.Is(ImportPending(db), dbtest.ErrRead) {
				t.Fatal("migration failure ignored")
			}
		})
	}
}

// Simulate a blocked advisory lock and inspect the actual timestamp bound to
// the first lease comparison. Stop at that comparison for all three paths.
func TestLeaseClockStartsAfterQueueLock(t *testing.T) {
	for _, op := range []string{"claim", "ack", "ack-run"} {
		t.Run(op, func(t *testing.T) {
			var acquired, bound time.Time
			steps := startQueue()
			steps[1].Check = func(string) { time.Sleep(15 * time.Millisecond); acquired = time.Now().UTC() }
			db := dbtest.Open(t, append(steps,
				dbtest.Step{SQL: "lease_until >", Write: op == "ack", Err: dbtest.ErrRead},
				dbtest.Step{SQL: "ROLLBACK", Write: true})...)
			capture := func(tx *gorm.DB) {
				for _, v := range tx.Statement.Vars {
					if ts, ok := v.(time.Time); ok {
						bound = ts
						return
					}
				}
			}
			if err := db.Callback().Query().After("gorm:query").Register("test:lease_time", capture); err != nil {
				t.Fatal(err)
			}
			if err := db.Callback().Delete().After("gorm:delete").Register("test:lease_time", capture); err != nil {
				t.Fatal(err)
			}
			var err error
			switch op {
			case "claim":
				_, err = Claim(db, "one", id(2), time.Minute)
			case "ack":
				err = db.Transaction(func(tx *gorm.DB) error { return Acknowledge(tx, "one", id(2), []uuid.UUID{id(1)}) })
			case "ack-run":
				err = db.Transaction(func(tx *gorm.DB) error { return AcknowledgeRun(tx, "one", id(2)) })
			}
			if !errors.Is(err, dbtest.ErrRead) || acquired.IsZero() || bound.Before(acquired) {
				t.Fatalf("comparison %v, lock acquired %v, err %v", bound, acquired, err)
			}
		})
	}
}

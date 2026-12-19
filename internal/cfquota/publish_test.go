package cfquota

import (
	"errors"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
)

func TestQuotaRecoveryRequiresSuccessfulReadAndPublish(t *testing.T) {
	account := uuid.NewString()
	current := dbtest.Step{SQL: "FROM cf_accounts", Columns: "id value"}
	previous := dbtest.Step{SQL: "SELECT value FROM configs", Columns: "value", Rows: []dbtest.Row{{account}}}
	for name, steps := range map[string][]dbtest.Step{
		"usage query":   {{SQL: current.SQL, Err: dbtest.ErrRead}},
		"previous list": {current, {SQL: previous.SQL, Err: dbtest.ErrRead}},
		"publish failure": {current, previous,
			{SQL: "BEGIN", Write: true},
			{SQL: "INSERT INTO configs", Write: true, Err: dbtest.ErrRead},
			{SQL: "ROLLBACK", Write: true}},
	} {
		t.Run(name, func(t *testing.T) {
			released, err := StoreExhausted(dbtest.Open(t, steps...))
			if !errors.Is(err, dbtest.ErrRead) || len(released) != 0 {
				t.Fatalf("recovery on failed publication: %v, %v", released, err)
			}
		})
	}
	db := dbtest.Open(t, current, previous,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{SQL: "INSERT INTO configs", Write: true},
		dbtest.Step{SQL: "INSERT INTO configs", Write: true},
		dbtest.Step{SQL: "COMMIT", Write: true})
	if released, err := StoreExhausted(db); err != nil || len(released) != 1 || released[0].String() != account {
		t.Fatalf("valid recovery lost: %v, %v", released, err)
	}
}

// Audit C2: a list published for a previous UTC day must not filter anyone —
// the quota it described reset at midnight.
func TestExhaustedSetIgnoresStaleDay(t *testing.T) {
	account := uuid.NewString()
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02")
	db := dbtest.Open(t, dbtest.Step{SQL: "SELECT value FROM configs", Columns: "value", Rows: []dbtest.Row{{yesterday}}})
	set, err := ExhaustedSet(db)
	if err != nil || len(set) != 0 {
		t.Fatalf("stale-day list filtered accounts: %v, %v", set, err)
	}

	today := time.Now().UTC().Format("2006-01-02")
	db = dbtest.Open(t,
		dbtest.Step{SQL: "SELECT value FROM configs", Columns: "value", Rows: []dbtest.Row{{today}}},
		dbtest.Step{SQL: "SELECT value FROM configs", Columns: "value", Rows: []dbtest.Row{{account}}})
	set, err = ExhaustedSet(db)
	if err != nil || len(set) != 1 {
		t.Fatalf("same-day list lost: %v, %v", set, err)
	}
}

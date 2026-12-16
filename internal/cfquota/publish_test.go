package cfquota

import (
	"errors"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
)

func TestQuotaRecoveryRequiresSuccessfulReadAndPublish(t *testing.T) {
	account := uuid.NewString()
	current := dbtest.Step{SQL: "FROM cf_accounts", Columns: "id value"}
	previous := dbtest.Step{SQL: "SELECT value FROM configs", Columns: "value", Rows: []dbtest.Row{{account}}}
	for name, steps := range map[string][]dbtest.Step{
		"usage query":     {{SQL: current.SQL, Err: dbtest.ErrRead}},
		"previous list":   {current, {SQL: previous.SQL, Err: dbtest.ErrRead}},
		"publish failure": {current, previous, {SQL: "INSERT INTO configs", Write: true, Err: dbtest.ErrRead}},
	} {
		t.Run(name, func(t *testing.T) {
			released, err := StoreExhausted(dbtest.Open(t, steps...))
			if !errors.Is(err, dbtest.ErrRead) || len(released) != 0 {
				t.Fatalf("recovery on failed publication: %v, %v", released, err)
			}
		})
	}
	db := dbtest.Open(t, current, previous, dbtest.Step{SQL: "INSERT INTO configs", Write: true})
	if released, err := StoreExhausted(db); err != nil || len(released) != 1 || released[0].String() != account {
		t.Fatalf("valid recovery lost: %v, %v", released, err)
	}
}

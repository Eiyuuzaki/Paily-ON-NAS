package cfquota

import (
	"errors"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Astra-03: the test wrapper mirrors the caller-owned publication transaction.
func publishForAuditTest(db *gorm.DB) (PublishResult, error) {
	var result PublishResult
	err := db.Transaction(func(tx *gorm.DB) error {
		var err error
		result, err = PublishExhausted(tx)
		return err
	})
	if err != nil {
		return PublishResult{}, err
	}
	return result, nil
}

func recoveryPublishSteps(account, previous string) []dbtest.Step {
	return []dbtest.Step{
		{SQL: "BEGIN", Write: true},
		{SQL: "pg_advisory_xact_lock(733922", Write: true},
		{SQL: "hashtext('cfquota.publish')", Write: true},
		{SQL: "FROM cf_accounts a", Columns: "id account_tag value"},
		{
			SQL:     "SELECT value FROM configs",
			Columns: "value",
			Rows:    []dbtest.Row{{previous}},
		},
		{
			SQL:     "SELECT value FROM configs",
			Columns: "value",
			Rows:    []dbtest.Row{{"2000-01-01"}},
		},
		{
			SQL:     "SELECT value FROM configs",
			Columns: "value",
			Args:    dbtest.Row{StateKey},
		},
		{
			SQL:     "FOR KEY SHARE",
			Columns: "id",
			Rows:    []dbtest.Row{{account}},
		},
		{SQL: "INSERT INTO configs", Write: true},
		{SQL: "INSERT INTO configs", Write: true},
		{SQL: "INSERT INTO configs", Write: true},
		{
			SQL:     "SELECT value FROM configs",
			Columns: "value",
			Args:    dbtest.Row{RetestKey},
		},
		{
			SQL:     "SELECT value FROM configs",
			Columns: "value",
			Args:    dbtest.Row{RetestGenerationsKey},
		},
		{
			SQL:     "SELECT value FROM configs",
			Columns: "value",
			Args:    dbtest.Row{RetestQueuedAtKey},
		},
		{SQL: "INSERT INTO configs", Write: true},
		{SQL: "INSERT INTO configs", Write: true},
		{SQL: "INSERT INTO configs", Write: true},
		{SQL: "COMMIT", Write: true},
	}
}

func TestQuotaRecoveryRequiresSuccessfulReadAndPublish(t *testing.T) {
	account := uuid.NewString()
	for _, tc := range []struct {
		name  string
		index int
	}{
		{"usage query", 2},
		{"previous list", 3},
		{"previous day", 4},
		{"exhausted state", 5},
		{"account existence", 6},
		{"IDs publication", 7},
		{"day publication", 8},
		{"state publication", 9},
		{"retest queue read", 10},
		{"retest generations read", 11},
		{"retest queued-at read", 12},
		{"retest enqueue", 13},
		{"retest generations enqueue", 14},
		{"retest queued-at enqueue", 15},
	} {
		t.Run(tc.name, func(t *testing.T) {
			all := recoveryPublishSteps(account, account)
			steps := append([]dbtest.Step(nil), all[:tc.index+1]...)
			steps[tc.index].Err = dbtest.ErrRead
			steps = append(steps, dbtest.Step{SQL: "ROLLBACK", Write: true})

			result, err := publishForAuditTest(dbtest.Open(t, steps...))
			if !errors.Is(err, dbtest.ErrRead) ||
				len(result.Released) != 0 || len(result.Added) != 0 {
				t.Fatalf("recovery on failed publication: %+v, %v", result, err)
			}
		})
	}
}

// Astra-03: a failed enqueue rolls back the publication baseline. The scripted
// second transaction exposes the unchanged previous list, as PostgreSQL must.
func TestRetestEnqueueFailureRegeneratesReleaseOnRetry(t *testing.T) {
	account := uuid.NewString()
	first := recoveryPublishSteps(account, account)
	first = first[:15]
	first[14].Err = dbtest.ErrRead
	first = append(first, dbtest.Step{SQL: "ROLLBACK", Write: true})
	steps := append(first, recoveryPublishSteps(account, account)...)
	db := dbtest.Open(t, steps...)

	if result, err := publishForAuditTest(db); !errors.Is(err, dbtest.ErrRead) ||
		len(result.Released) != 0 {
		t.Fatalf("failed enqueue acknowledged: %+v, %v", result, err)
	}

	result, err := publishForAuditTest(db)
	if err != nil || len(result.Released) != 1 ||
		result.Released[0].String() != account {
		t.Fatalf("retry lost recovery diff: %+v, %v", result, err)
	}
}

// D-02: the raw list may retain a deleted account, but neither the returned
// release set nor the retest append may contain it.
func TestReleasedExcludesDeletedAccounts(t *testing.T) {
	existing := uuid.NewString()
	deleted := uuid.NewString()
	db := dbtest.Open(t, recoveryPublishSteps(existing, existing+","+deleted)...)

	result, err := publishForAuditTest(db)
	if err != nil || len(result.Released) != 1 ||
		result.Released[0].String() != existing {
		t.Fatalf("deleted account released: %+v, %v", result, err)
	}
}

func TestOnlyDeletedPreviousAccountsDoNotQueueRetest(t *testing.T) {
	deleted := uuid.NewString()
	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{SQL: "pg_advisory_xact_lock(733922", Write: true},
		dbtest.Step{SQL: "hashtext('cfquota.publish')", Write: true},
		dbtest.Step{SQL: "FROM cf_accounts a", Columns: "id account_tag value"},
		dbtest.Step{
			SQL: "SELECT value FROM configs", Columns: "value",
			Rows: []dbtest.Row{{deleted}},
		},
		dbtest.Step{
			SQL: "SELECT value FROM configs", Columns: "value",
			Rows: []dbtest.Row{{"2000-01-01"}},
		},
		dbtest.Step{
			SQL: "SELECT value FROM configs", Columns: "value",
			Args: dbtest.Row{StateKey},
		},
		dbtest.Step{SQL: "FOR KEY SHARE", Columns: "id"},
		dbtest.Step{SQL: "INSERT INTO configs", Write: true},
		dbtest.Step{SQL: "INSERT INTO configs", Write: true},
		dbtest.Step{SQL: "INSERT INTO configs", Write: true},
		dbtest.Step{SQL: "COMMIT", Write: true},
	)

	result, err := publishForAuditTest(db)
	if err != nil || len(result.Released) != 0 || len(result.Added) != 0 {
		t.Fatalf("deleted-only publication: %+v, %v", result, err)
	}
}

// Audit C2: a list published for a previous UTC day must not filter anyone —
// the quota it described reset at midnight.
func TestExhaustedSetIgnoresStaleDay(t *testing.T) {
	account := uuid.NewString()
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02")
	db := dbtest.Open(t, dbtest.Step{
		SQL: "SELECT value FROM configs", Columns: "value",
		Rows: []dbtest.Row{{yesterday}},
	})
	set, err := ExhaustedSet(db)
	if err != nil || len(set) != 0 {
		t.Fatalf("stale-day list filtered accounts: %v, %v", set, err)
	}

	today := time.Now().UTC().Format("2006-01-02")
	db = dbtest.Open(t,
		dbtest.Step{
			SQL: "SELECT value FROM configs", Columns: "value",
			Rows: []dbtest.Row{{today}},
		},
		dbtest.Step{
			SQL: "SELECT value FROM configs", Columns: "value",
			Rows: []dbtest.Row{{account}},
		},
	)
	set, err = ExhaustedSet(db)
	if err != nil || len(set) != 1 {
		t.Fatalf("same-day list lost: %v, %v", set, err)
	}
}

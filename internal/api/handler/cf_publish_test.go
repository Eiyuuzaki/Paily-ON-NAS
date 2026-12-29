package handler

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cfquota"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
)

type quotaAuditRebuildCounter struct {
	calls int
}

func (r *quotaAuditRebuildCounter) TriggerRebuild(context.Context) {
	r.calls++
}

// A-35: a same-day unchanged set is quiet, while republishing an account after
// its old day expired changes the effective set and must notify distribution.
func TestPublishUsageQuotaRebuildsOnEffectiveSetChanges(t *testing.T) {
	for _, tc := range []struct {
		name        string
		exhausted   bool
		previous    bool
		staleDay    bool
		wantRebuild int
	}{
		{"added", true, false, false, 1},
		{"unchanged", true, true, false, 0},
		{"empty", false, false, false, 0},
		{"stale baseline", true, true, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := uuid.NewString()
			now := time.Now().UTC()
			day := now.Format("2006-01-02")
			if tc.staleDay {
				day = now.AddDate(0, 0, -1).Format("2006-01-02")
			}
			previous := ""
			if tc.previous {
				previous = account
			}
			var usage []dbtest.Row
			if tc.exhausted {
				value := fmt.Sprintf(
					`{"fetched_at":%q,"payload":{"account_tag":"visible-tag","total_today":100,"quota_daily":100}}`,
					now.Format(time.RFC3339Nano),
				)
				usage = []dbtest.Row{{account, "visible-tag", value}}
			}
			counter := &quotaAuditRebuildCounter{}
			db := dbtest.Open(t,
				dbtest.Step{SQL: "BEGIN", Write: true},
				dbtest.Step{SQL: "pg_advisory_xact_lock(733922", Write: true},
				dbtest.Step{SQL: "hashtext('cfquota.publish')", Write: true},
				dbtest.Step{
					SQL: "FROM cf_accounts a", Columns: "id account_tag value", Rows: usage,
				},
				dbtest.Step{
					SQL: "SELECT value FROM configs", Columns: "value",
					Rows: []dbtest.Row{{previous}},
				},
				dbtest.Step{
					SQL: "SELECT value FROM configs", Columns: "value",
					Rows: []dbtest.Row{{day}},
				},
				dbtest.Step{
					SQL: "SELECT value FROM configs", Columns: "value",
					Args: dbtest.Row{cfquota.StateKey},
				},
				dbtest.Step{SQL: "INSERT INTO configs", Write: true},
				dbtest.Step{SQL: "INSERT INTO configs", Write: true},
				dbtest.Step{SQL: "INSERT INTO configs", Write: true},
				dbtest.Step{SQL: "COMMIT", Write: true},
			)

			if err := publishUsageQuota(context.Background(), db, counter); err != nil {
				t.Fatal(err)
			}
			if counter.calls != tc.wantRebuild {
				t.Fatalf("rebuild calls: got %d, want %d", counter.calls, tc.wantRebuild)
			}
		})
	}
}

// Astra-03: optimistic node restoration belongs to the publication transaction;
// its failure cannot acknowledge publication or notify distribution.
func TestPublishUsageQuotaRestoreFailureRollsBackWithoutRebuild(t *testing.T) {
	account := uuid.NewString()
	counter := &quotaAuditRebuildCounter{}
	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{SQL: "pg_advisory_xact_lock(733922", Write: true},
		dbtest.Step{SQL: "hashtext('cfquota.publish')", Write: true},
		dbtest.Step{SQL: "FROM cf_accounts a", Columns: "id account_tag value"},
		dbtest.Step{
			SQL: "SELECT value FROM configs", Columns: "value",
			Rows: []dbtest.Row{{account}},
		},
		dbtest.Step{
			SQL: "SELECT value FROM configs", Columns: "value",
			Rows: []dbtest.Row{{"2000-01-01"}},
		},
		dbtest.Step{
			SQL: "SELECT value FROM configs", Columns: "value",
			Args: dbtest.Row{cfquota.StateKey},
		},
		dbtest.Step{
			SQL: "FOR KEY SHARE", Columns: "id",
			Rows: []dbtest.Row{{account}},
		},
		dbtest.Step{SQL: "INSERT INTO configs", Write: true},
		dbtest.Step{SQL: "INSERT INTO configs", Write: true},
		dbtest.Step{SQL: "INSERT INTO configs", Write: true},
		dbtest.Step{
			SQL: "SELECT value FROM configs", Columns: "value",
			Args: dbtest.Row{cfquota.RetestKey},
		},
		dbtest.Step{
			SQL: "SELECT value FROM configs", Columns: "value",
			Args: dbtest.Row{cfquota.RetestGenerationsKey},
		},
		dbtest.Step{
			SQL: "SELECT value FROM configs", Columns: "value",
			Args: dbtest.Row{cfquota.RetestQueuedAtKey},
		},
		dbtest.Step{SQL: "INSERT INTO configs", Write: true},
		dbtest.Step{SQL: "INSERT INTO configs", Write: true},
		dbtest.Step{SQL: "INSERT INTO configs", Write: true},
		dbtest.Step{SQL: "ORDER BY id FOR NO KEY UPDATE", Columns: "id"},
		dbtest.Step{SQL: "UPDATE nodes", Write: true, Err: dbtest.ErrRead},
		dbtest.Step{SQL: "ROLLBACK", Write: true},
	)

	err := publishUsageQuota(context.Background(), db, counter)
	if !errors.Is(err, dbtest.ErrRead) || counter.calls != 0 {
		t.Fatalf("failed restore acknowledged: %v, rebuilds=%d", err, counter.calls)
	}
}

func TestPublishUsageQuotaRecoveryNotifiesAfterCommit(t *testing.T) {
	account := uuid.NewString()
	counter := &quotaAuditRebuildCounter{}
	db := dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{SQL: "pg_advisory_xact_lock(733922", Write: true},
		dbtest.Step{SQL: "hashtext('cfquota.publish')", Write: true},
		dbtest.Step{SQL: "FROM cf_accounts a", Columns: "id account_tag value"},
		dbtest.Step{
			SQL: "SELECT value FROM configs", Columns: "value",
			Rows: []dbtest.Row{{account}},
		},
		dbtest.Step{
			SQL: "SELECT value FROM configs", Columns: "value",
			Rows: []dbtest.Row{{"2000-01-01"}},
		},
		dbtest.Step{
			SQL: "SELECT value FROM configs", Columns: "value",
			Args: dbtest.Row{cfquota.StateKey},
		},
		dbtest.Step{
			SQL: "FOR KEY SHARE", Columns: "id",
			Rows: []dbtest.Row{{account}},
		},
		dbtest.Step{SQL: "INSERT INTO configs", Write: true},
		dbtest.Step{SQL: "INSERT INTO configs", Write: true},
		dbtest.Step{SQL: "INSERT INTO configs", Write: true},
		dbtest.Step{
			SQL: "SELECT value FROM configs", Columns: "value",
			Args: dbtest.Row{cfquota.RetestKey},
		},
		dbtest.Step{
			SQL: "SELECT value FROM configs", Columns: "value",
			Args: dbtest.Row{cfquota.RetestGenerationsKey},
		},
		dbtest.Step{
			SQL: "SELECT value FROM configs", Columns: "value",
			Args: dbtest.Row{cfquota.RetestQueuedAtKey},
		},
		dbtest.Step{SQL: "INSERT INTO configs", Write: true},
		dbtest.Step{SQL: "INSERT INTO configs", Write: true},
		dbtest.Step{SQL: "INSERT INTO configs", Write: true},
		dbtest.Step{SQL: "ORDER BY id FOR NO KEY UPDATE", Columns: "id"},
		dbtest.Step{
			SQL: "UPDATE nodes", Write: true,
			Check: func(sql string) {
				if !strings.Contains(sql, "cf_account_id IN") || strings.Contains(sql, "ANY(") {
					t.Fatalf("restore must use dialect-neutral IN, got %q", sql)
				}
			},
		},
		dbtest.Step{
			SQL: "COMMIT", Write: true,
			Check: func(string) {
				if counter.calls != 0 {
					t.Fatal("rebuild triggered before commit")
				}
			},
		},
	)

	if err := publishUsageQuota(context.Background(), db, counter); err != nil {
		t.Fatal(err)
	}
	if counter.calls != 1 {
		t.Fatalf("recovery rebuilds=%d", counter.calls)
	}
}

func TestRetestClaimsAreMachineConfig(t *testing.T) {
	for _, key := range []string{
		"cf_retest_claim_default",
		"cf_retest_claim_edge",
		cfquota.RetestGenerationsKey,
		cfquota.RetestQueuedAtKey,
		cfquota.StateKey,
	} {
		if !isMachineConfigKey(key) {
			t.Fatalf("claim is operator-editable: %s", key)
		}
	}
}

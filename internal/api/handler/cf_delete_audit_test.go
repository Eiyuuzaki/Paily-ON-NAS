package handler

import (
	"context"
	"database/sql/driver"
	"net/http"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cfquota"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
)

func TestDeleteAccountTransactionAuditD02(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		missing, failNodes, failCache bool
		status                        int
	}{
		{"commit", false, false, false, http.StatusOK},
		{"missing", true, false, false, http.StatusNotFound},
		{"node failure", false, true, false, http.StatusInternalServerError},
		{"cache failure", false, false, true, http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := uuid.New()
			steps := []dbtest.Step{
				{SQL: "BEGIN", Write: true},
				{SQL: "SELECT pg_advisory_xact_lock", Write: true},
				{SQL: `DELETE FROM "cf_accounts"`, Write: true, NoMatch: tc.missing},
			}
			switch {
			case tc.missing:
				steps = append(steps, dbtest.Step{SQL: "ROLLBACK", Write: true})
			case tc.failNodes:
				steps = append(steps, dbtest.Step{SQL: `UPDATE "nodes"`, Write: true, Err: dbtest.ErrRead},
					dbtest.Step{SQL: "ROLLBACK", Write: true})
			case tc.failCache:
				steps = append(steps, dbtest.Step{SQL: `UPDATE "nodes"`, Write: true},
					dbtest.Step{SQL: "SELECT pg_advisory_xact_lock", Write: true},
					dbtest.Step{SQL: `FROM "cf_accounts"`, Write: false},
					dbtest.Step{SQL: `FROM "nodes"`, Write: false},
					dbtest.Step{SQL: `DELETE FROM "configs"`, Write: true, Args: []driver.Value{cfquota.CacheKey(id)}, Err: dbtest.ErrRead},
					dbtest.Step{SQL: "ROLLBACK", Write: true})
			default:
				steps = append(steps, dbtest.Step{SQL: `UPDATE "nodes"`, Write: true},
					dbtest.Step{SQL: "SELECT pg_advisory_xact_lock", Write: true},
					dbtest.Step{SQL: `FROM "cf_accounts"`, Write: false},
					dbtest.Step{SQL: `FROM "nodes"`, Write: false},
					dbtest.Step{SQL: `DELETE FROM "configs"`, Write: true, Args: []driver.Value{cfquota.CacheKey(id)}},
					dbtest.Step{SQL: "COMMIT", Write: true})
			}
			h := NewCFHandler(dbtest.Open(t, steps...))
			rebuilt := 0
			h.SetRebuildTrigger(func(context.Context) { rebuilt++ })
			w := serveOwnershipAudit(t, http.MethodDelete, id, "", h.DeleteAccount)
			if w.Code != tc.status {
				t.Fatalf("status=%d want=%d body=%s", w.Code, tc.status, w.Body.String())
			}
			want := 0
			if tc.status == http.StatusOK {
				want = 1
			}
			if rebuilt != want {
				t.Fatalf("rebuilds=%d want=%d", rebuilt, want)
			}
			if tc.missing && !strings.Contains(w.Body.String(), "account not found") {
				t.Fatalf("missing account response: %s", w.Body.String())
			}
		})
	}
}

package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func TestCoverageDistinguishesEmptyHistoryFromFailedReads(t *testing.T) {
	settings := dbtest.Step{SQL: "configs", Columns: "key value"}
	summary := dbtest.Step{SQL: "node_deep_checks", Columns: "alive", Rows: []dbtest.Row{{int64(0)}}}
	for _, tc := range []struct {
		name   string
		steps  []dbtest.Step
		status int
	}{
		{"settings unavailable", []dbtest.Step{{SQL: "configs", Err: dbtest.ErrRead}}, 500},
		{"history unavailable", []dbtest.Step{settings, summary, {SQL: "checker_runs", Err: dbtest.ErrRead}}, 500},
		{"empty history", []dbtest.Step{settings, summary, {SQL: "checker_runs", Columns: "run_id nodes completed_at"}}, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodGet, "/coverage", nil)
			NewPathQualityHandler(dbtest.Open(t, tc.steps...)).Coverage(c)
			if w.Code != tc.status || strings.Contains(w.Body.String(), dbtest.ErrRead.Error()) {
				t.Fatalf("coverage: %d %s", w.Code, w.Body.String())
			}
			if tc.status == 200 && !strings.Contains(w.Body.String(), `"recent_rounds":[]`) {
				t.Fatalf("empty history must be an array: %s", w.Body.String())
			}
		})
	}
}

func TestAccountHealthDistinguishesMissingAccountAndFailedLookup(t *testing.T) {
	id := uuid.NewString()
	account := dbtest.Step{SQL: "cf_accounts", Columns: "id", Rows: []dbtest.Row{{id}}}
	count := dbtest.Step{SQL: "nodes", Columns: "total alive", Rows: []dbtest.Row{{int64(1), int64(1)}}}
	for _, tc := range []struct {
		name   string
		steps  []dbtest.Step
		status int
	}{
		{"missing", []dbtest.Step{{SQL: "cf_accounts", Columns: "id"}}, 404},
		{"lookup failed", []dbtest.Step{{SQL: "cf_accounts", Err: dbtest.ErrRead}}, 500},
		{"quota failed", []dbtest.Step{account, count, {SQL: "cf_accounts", Err: dbtest.ErrRead}}, 500},
		{"limit failed", []dbtest.Step{account, count, {SQL: "cf_accounts", Columns: "id value"}, {SQL: "configs", Err: dbtest.ErrRead}}, 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/check", nil)
			c.Params = gin.Params{{Key: "id", Value: id}}
			NewCFHandler(dbtest.Open(t, tc.steps...)).CheckAccount(c)
			if w.Code != tc.status || strings.Contains(w.Body.String(), dbtest.ErrRead.Error()) {
				t.Fatalf("health: %d %s", w.Code, w.Body.String())
			}
		})
	}
}

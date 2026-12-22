package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func TestDeleteAccountTokenStagingA33(t *testing.T) {
	for _, tt := range []struct {
		name   string
		steps  []dbtest.Step
		status int
	}{
		{
			name: "delete fails",
			steps: []dbtest.Step{
				{SQL: "BEGIN", Write: true},
				{SQL: "SELECT pg_advisory_xact_lock", Write: true},
				{SQL: `DELETE FROM "cf_accounts"`, Write: true, Err: dbtest.ErrRead},
				{SQL: "ROLLBACK", Write: true},
			},
			status: http.StatusInternalServerError,
		},
		{
			name: "missing account restores token",
			steps: []dbtest.Step{
				{SQL: "BEGIN", Write: true},
				{SQL: "SELECT pg_advisory_xact_lock", Write: true},
				{SQL: `DELETE FROM "cf_accounts"`, Write: true, NoMatch: true},
				{SQL: "ROLLBACK", Write: true},
			},
			status: http.StatusNotFound,
		},
		{
			name: "later transaction failure restores token",
			steps: []dbtest.Step{
				{SQL: "BEGIN", Write: true},
				{SQL: "SELECT pg_advisory_xact_lock", Write: true},
				{SQL: `DELETE FROM "cf_accounts"`, Write: true},
				{SQL: `UPDATE "nodes"`, Write: true, Err: dbtest.ErrRead},
				{SQL: "ROLLBACK", Write: true},
			},
			status: http.StatusInternalServerError,
		},
		{
			name: "committed delete discards token",
			steps: []dbtest.Step{
				{SQL: "BEGIN", Write: true},
				{SQL: "SELECT pg_advisory_xact_lock", Write: true},
				{SQL: `DELETE FROM "cf_accounts"`, Write: true},
				{SQL: `UPDATE "nodes"`, Write: true},
				{SQL: "SELECT pg_advisory_xact_lock", Write: true},
				{SQL: `FROM "cf_accounts"`, Write: false},
				{SQL: `FROM "nodes"`, Write: false},
				{SQL: `DELETE FROM "configs"`, Write: true},
				{SQL: "COMMIT", Write: true},
			},
			status: http.StatusOK,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("CF_TOKEN_DIR", t.TempDir())
			id := uuid.New()
			if err := writeTokenFile(id, a33Token); err != nil {
				t.Fatal(err)
			}
			// Check the failure window itself, not only the final state:
			// DB deletion must see a recoverable staged token (audit A-33).
			tt.steps[2].Check = func(_ string) {
				a33AssertAbsent(t, cfTokenPath(id))
				a33AssertToken(t, cfTokenStagingPath(id))
			}
			h := NewCFHandler(dbtest.Open(t, tt.steps...))
			rebuilds := 0
			h.SetRebuildTrigger(func(context.Context) { rebuilds++ })
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodDelete, "/accounts/"+id.String(), nil)
			c.Params = gin.Params{{Key: "id", Value: id.String()}}
			h.DeleteAccount(c)
			if w.Code != tt.status {
				t.Fatalf("got status %d, want %d; body: %s", w.Code, tt.status, w.Body.String())
			}
			a33AssertAbsent(t, cfTokenStagingPath(id))
			if tt.status == http.StatusOK {
				a33AssertAbsent(t, cfTokenPath(id))
				if rebuilds != 1 {
					t.Fatalf("got %d rebuilds after success, want 1", rebuilds)
				}
			} else {
				a33AssertToken(t, cfTokenPath(id))
				if rebuilds != 0 {
					t.Fatalf("got %d rebuilds after failure, want 0", rebuilds)
				}
			}
		})
	}
}

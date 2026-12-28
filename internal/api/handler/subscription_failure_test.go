package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/auth"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/gin-gonic/gin"
)

func TestSubscriptionReadFailureRefusesUntilRecovery(t *testing.T) {
	db := dbtest.Open(t, dbtest.Step{SQL: "SELECT value", Err: dbtest.ErrRead}, dbtest.Step{SQL: "SELECT value", Columns: "value", Rows: []dbtest.Row{{""}}})
	mgr := NewSubscribeTokenManager(db, "")
	router := gin.New()
	router.GET("/subscription", auth.SubscribeTokenMiddleware(mgr.GetContext, false), func(c *gin.Context) { c.Status(http.StatusNoContent) })
	for _, want := range []int{http.StatusServiceUnavailable, http.StatusNoContent} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/subscription", nil))
		if w.Code != want {
			t.Fatalf("subscription status=%d, want %d", w.Code, want)
		}
	}
}

func TestSubscriptionSeedDoesNotReplaceConcurrentSetting(t *testing.T) {
	db := dbtest.Open(t, dbtest.Step{SQL: "SELECT value", Columns: "value"},
		dbtest.Step{SQL: "DO NOTHING", Write: true, NoMatch: true},
		dbtest.Step{SQL: "SELECT value", Columns: "value", Rows: []dbtest.Row{{"new"}}},
		dbtest.Step{SQL: "INSERT INTO configs", Write: true, Err: dbtest.ErrRead})
	mgr := NewSubscribeTokenManager(db, "old")
	if v, err := mgr.Get(); err != nil || v != "new" {
		t.Fatal("seed did not respect the authoritative row")
	}
	if err := mgr.Set("change"); err == nil {
		t.Fatal("unsaved setting reported success")
	}
	if v, err := mgr.Get(); err != nil || v != "new" {
		t.Fatal("unsaved setting entered cache")
	}
}

package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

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

// Reaudit5 concurrency M3: while one request refreshes an expired token
// snapshot, concurrent subscription auth serves the previous token within
// its grace window instead of queueing behind the refresh.
func TestTokenServesStaleDuringRefresh(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	db := dbtest.Open(t, dbtest.Step{
		SQL: "SELECT value", Columns: "value", Rows: []dbtest.Row{{"new"}},
		Check: func(string) { close(entered); <-release },
	})
	mgr := NewSubscribeTokenManager(db, "")
	mgr.snap.Store(&tokenSnapshot{value: "old", until: time.Now().Add(-time.Second)})
	claimer := make(chan error, 1)
	go func() {
		_, err := mgr.GetContext(context.Background())
		claimer <- err
	}()
	<-entered
	start := time.Now()
	v, err := mgr.GetContext(context.Background())
	if err != nil || v != "old" {
		t.Fatalf("concurrent Get = %q, %v; want stale token", v, err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("concurrent Get queued behind refresh for %v", elapsed)
	}
	close(release)
	if err := <-claimer; err != nil {
		t.Fatal(err)
	}
	if v, err := mgr.Get(); err != nil || v != "new" {
		t.Fatalf("after refresh Get = %q, %v", v, err)
	}
}

package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/config"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/gin-gonic/gin"
)

// Panel subscription links carry the injected host-side port (compose
// CORE_PORT), not a hardcoded 21380: remapping CORE_PORT used to leave
// every copied link pointing at a dead port.
func TestExtAccessRootReportsInjectedLanPort(t *testing.T) {
	db := dbtest.Open(t,
		dbtest.Step{SQL: "SELECT value", Columns: "value", Rows: []dbtest.Row{{"example-subscribe-token"}}},
		dbtest.Step{SQL: "SELECT value", Columns: "value", Rows: []dbtest.Row{{""}}},
	)
	h := NewExtAccessHandler(db, NewSubscribeTokenManager(db, ""), config.ServerConfig{Port: 21380, LanPort: 31380, LanViaUI: true}, true)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/extaccess", nil)
	h.Root(c)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var body struct {
		LanPort      int  `json:"lan_port"`
		LanViaUI     bool `json:"lan_via_ui"`
		RequireToken bool `json:"require_token"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.LanPort != 31380 {
		t.Fatalf("lan_port = %d, want injected 31380", body.LanPort)
	}
	if !body.LanViaUI {
		t.Fatal("UI proxy preference missing from response")
	}
	if !body.RequireToken {
		t.Fatal("require_token = false, want the injected subscribe_require_token reported")
	}
}

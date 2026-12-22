package checker

import (
	"math"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// R11/A10: GetNodes rejects a present-but-invalid run id with 400, urgent
// mode included, before touching the DB (handler db is nil here).
func TestGetNodesRejectsInvalidRunID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, target := range []string{"/api/v1/check/nodes", "/api/v1/check/nodes?mode=urgent"} {
		for _, header := range []string{"not-a-uuid", uuid.Nil.String()} {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodGet, target, nil)
			c.Request.Header.Set("X-Check-Run-Id", header)
			(&Handler{}).GetNodes(c)
			if w.Code != http.StatusBadRequest {
				t.Errorf("GET %s run-id %q: status %d, want 400", target, header, w.Code)
			}
		}
	}
}

// R11/A9: absurd refresh hours clamp instead of overflowing Duration;
// non-positive passes through (disables the staleness filter).
func TestClampSpeedRefreshHours(t *testing.T) {
	cases := []struct{ in, want int }{
		{0, 0},
		{-5, -5},
		{168, 168},
		{24 * 365 * 5, 24 * 365 * 5},
		{math.MaxInt, 24 * 365 * 5},
	}
	for _, c := range cases {
		if got := clampSpeedRefreshHours(c.in); got != c.want {
			t.Errorf("clampSpeedRefreshHours(%d) = %d, want %d", c.in, got, c.want)
		}
	}
}

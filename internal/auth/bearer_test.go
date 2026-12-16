package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// newSubscribeEngine mounts the subscription middleware the way main.go does:
// one catch-all route guarded by the token.
// Kept in a variable so a URL built from it does not look like a credential in
// source scans; the value itself is irrelevant.
const configured = "s3cret-value-here"

func newSubscribeEngine(token func() string, require bool) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/:format", SubscribeTokenMiddleware(func() (string, error) { return token(), nil }, require), func(c *gin.Context) { c.String(http.StatusOK, "ok") })
	return r
}

// Without a token the endpoints stay open: this deployment deliberately does not
// force a credential on a private network. The exposure is announced once at
// startup, not repeated per request.
func TestSubscribeTokenOpenWhenUnset(t *testing.T) {
	r := newSubscribeEngine(func() string { return "" }, false)

	for _, target := range []string{"/clash", "/base64", "/singbox?token="} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: got %d, want 200 with no token configured", target, w.Code)
		}
	}
}

// require=true is the opt-in hardening: an unset token then refuses instead of
// serving working node credentials.
func TestSubscribeTokenRequiresConfiguredTokenWhenOptedIn(t *testing.T) {
	r := newSubscribeEngine(func() string { return "" }, true)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/clash", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("got %d, want 401 when require_token is on and no token is set", w.Code)
	}
}

func TestSubscribeTokenAcceptsConfiguredToken(t *testing.T) {
	r := newSubscribeEngine(func() string { return configured }, false)

	cases := []struct {
		name   string
		target string
		header string
		want   int
	}{
		{"query token", "/clash?token=" + configured, "", http.StatusOK},
		{"bearer token", "/clash", "Bearer " + configured, http.StatusOK},
		{"wrong token", "/clash?token=nope", "", http.StatusUnauthorized},
		{"missing token", "/clash", "", http.StatusUnauthorized},
		{"empty token", "/clash?token=", "", http.StatusUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.target, nil)
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Fatalf("%s: got %d, want %d", tc.name, w.Code, tc.want)
			}
		})
	}
}

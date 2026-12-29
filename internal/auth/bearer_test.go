package auth

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// newSubscribeEngine mounts the subscription middleware the way main.go does:
// one catch-all route guarded by the token.
// Use an explicit placeholder and derive the negative case from it.
const configured = "CHANGE_ME"

func newSubscribeEngine(token func() string, require bool) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/:format", SubscribeTokenMiddleware(func(context.Context) (string, error) { return token(), nil }, require), func(c *gin.Context) { c.String(http.StatusOK, "ok") })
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

func TestAdminJWTMiddlewareUsesCurrentPasswordEpoch(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const secret = "CHANGE_ME_JWT_SECRET"
	const password = "CHANGE_ME_ADMIN_PASSWORD"
	token, err := IssueAccessToken(secret, password)
	if err != nil {
		t.Fatal(err)
	}

	newRouter := func(currentPassword string) *gin.Engine {
		r := gin.New()
		r.GET("/", AdminJWTMiddleware(secret, currentPassword), func(c *gin.Context) {
			c.Status(http.StatusNoContent)
		})
		return r
	}
	request := func(r *gin.Engine) int {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code
	}

	if got := request(newRouter(password)); got != http.StatusNoContent {
		t.Fatalf("expected current credentials to work, got %d, want 204", got)
	}
	if got := request(newRouter("changed-password")); got != http.StatusUnauthorized {
		t.Fatalf("token issued before password change: got %d, want 401", got)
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
		{"wrong token", "/clash?token=" + configured + "-wrong", "", http.StatusUnauthorized},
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

func TestSubscribeTokenFailureThrottle(t *testing.T) {
	r := newSubscribeEngine(func() string { return "0123456789abcdef-token" }, true)
	for i := 0; i < subscribeFailureLimit; i++ {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/clash?token=wrong", nil))
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: got %d, want 401", i, w.Code)
		}
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/clash?token=wrong", nil))
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
		t.Fatalf("over-limit attempt: got %d, want 429 with Retry-After", w.Code)
	}
}

// A correct token passes and clears the failure count even while the IP
// is over the limit (reaudit5 cross-review M4): the blocked check used to
// run first, so a shared NAT address stayed locked out for the whole
// window no matter who presented the right token.
func TestSubscribeTokenCorrectWhileBlockedClears(t *testing.T) {
	r := newSubscribeEngine(func() string { return "0123456789abcdef-token" }, true)
	for i := 0; i < subscribeFailureLimit; i++ {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/clash?token=wrong", nil))
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: got %d, want 401", i, w.Code)
		}
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/clash?token=0123456789abcdef-token", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("correct token while blocked: got %d, want 200", w.Code)
	}
	// Count cleared: a wrong token is a plain 401 again, not 429.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/clash?token=wrong", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token after clear: got %d, want 401", w.Code)
	}
}

// The throttle map has a hard cap even when every entry is inside its
// window (rotating source IPs): eviction drops the oldest windows.
func TestSubscribeThrottleHardCap(t *testing.T) {
	th := newSubscribeThrottle()
	base := time.Now()
	for i := 0; i < subscribeThrottleMax+500; i++ {
		th.fail(fmt.Sprintf("192.0.2.%d.%d", i/256, i%256), base.Add(time.Duration(i)*time.Millisecond))
	}
	if len(th.seen) > subscribeThrottleMax {
		t.Fatalf("throttle map size = %d, want <= %d", len(th.seen), subscribeThrottleMax)
	}
}

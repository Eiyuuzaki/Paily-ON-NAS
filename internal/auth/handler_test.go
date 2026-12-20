package auth

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func newLoginRouter(h *Handler) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	if err := r.SetTrustedProxies(nil); err != nil {
		panic(err)
	}
	r.POST("/login", h.Login)
	r.POST("/refresh", h.Refresh)
	return r
}

func loginBody(pw string) string {
	return fmt.Sprintf(`{"password":%q}`, pw)
}

func doLoginFrom(r *gin.Engine, body, remoteAddr, forwardedFor string) int {
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(body))
	req.RemoteAddr = remoteAddr
	if forwardedFor != "" {
		req.Header.Set("X-Forwarded-For", forwardedFor)
	}
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w.Code
}

func doLogin(r *gin.Engine, body string) int {
	return doLoginFrom(r, body, "192.0.2.10:1234", "")
}

func newClientIPRouter(trustedProxies []string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	if err := r.SetTrustedProxies(trustedProxies); err != nil {
		panic(err)
	}
	r.GET("/", func(c *gin.Context) {
		c.String(http.StatusOK, c.ClientIP())
	})
	return r
}

func clientIP(r *gin.Engine, remoteAddr, forwardedFor string) string {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = remoteAddr
	req.Header.Set("X-Forwarded-For", forwardedFor)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w.Body.String()
}

func TestRefreshRotationRejectsReplay(t *testing.T) {
	h := NewHandler("correct-horse", strings.Repeat("k", 32))
	login := newLoginRouter(h)
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(loginBody("correct-horse")))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	login.ServeHTTP(w, req)
	var issued loginResponse
	if err := json.Unmarshal(w.Body.Bytes(), &issued); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"refresh_token":%q}`, issued.RefreshToken)
	refresh := func() int {
		req := httptest.NewRequest(http.MethodPost, "/refresh", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		login.ServeHTTP(w, req)
		return w.Code
	}
	if got := refresh(); got != http.StatusOK {
		t.Fatalf("first refresh: got %d", got)
	}
	if got := refresh(); got != http.StatusUnauthorized {
		t.Fatalf("replayed refresh: got %d, want 401", got)
	}
}

func TestLoginRejectsOversizedBody(t *testing.T) {
	h := NewHandler("correct-horse", strings.Repeat("k", 32))
	r := newLoginRouter(h)
	big := loginBody(strings.Repeat("a", 8<<10))
	if code := doLogin(r, big); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized login body: got %d, want 413", code)
	}
}

func TestLoginThrottleAfterRepeatedFailures(t *testing.T) {
	h := NewHandler("correct-horse", strings.Repeat("k", 32))
	r := newLoginRouter(h)
	bad := loginBody("wrong")
	for i := 0; i < loginThrottleAfter; i++ {
		if code := doLogin(r, bad); code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: got %d want 401", i, code)
		}
	}
	if code := doLogin(r, bad); code != http.StatusTooManyRequests {
		t.Fatalf("after %d failures: got %d want 429", loginThrottleAfter, code)
	}
	// The right password is refused while the lock window is active too.
	if code := doLogin(r, loginBody("correct-horse")); code != http.StatusTooManyRequests {
		t.Fatalf("correct password during lock: got %d want 429", code)
	}
}

func TestClientIPIgnoresXFFWithoutTrustedProxy(t *testing.T) {
	r := newClientIPRouter(nil)

	got := clientIP(r, "192.0.2.10:1234", "198.51.100.20")
	if got != "192.0.2.10" {
		t.Fatalf("got ClientIP %q, want RemoteAddr IP %q", got, "192.0.2.10")
	}
}

func TestClientIPUsesXFFFromTrustedProxy(t *testing.T) {
	r := newClientIPRouter([]string{"192.0.2.0/24"})

	got := clientIP(r, "192.0.2.10:1234", "198.51.100.20, 192.0.2.30")
	if got != "198.51.100.20" {
		t.Fatalf("got ClientIP %q, want forwarded client IP %q", got, "198.51.100.20")
	}
}

func TestLoginThrottleDoesNotVaryWithForgedXFFWithoutTrustedProxy(t *testing.T) {
	h := NewHandler("correct-horse", strings.Repeat("k", 32))
	r := newLoginRouter(h)
	bad := loginBody("wrong")
	remoteAddr := "192.0.2.10:1234"

	for i := 0; i < loginThrottleAfter; i++ {
		if code := doLoginFrom(r, bad, remoteAddr, "198.51.100.20"); code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: got %d want 401", i, code)
		}
	}

	if code := doLoginFrom(r, bad, remoteAddr, "203.0.113.40"); code != http.StatusTooManyRequests {
		t.Fatalf("forged XFF changed throttle key: got %d want 429", code)
	}
}

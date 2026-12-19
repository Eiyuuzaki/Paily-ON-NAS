package auth

import (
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
	r.POST("/login", h.Login)
	return r
}

func loginBody(pw string) string {
	return fmt.Sprintf(`{"password":%q}`, pw)
}

func doLogin(r *gin.Engine, body string) int {
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w.Code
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

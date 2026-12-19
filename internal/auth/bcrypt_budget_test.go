package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
)

// Verify 9-S06: bcrypt comparisons run under a process-wide budget; a
// queued login whose client disconnects is answered 408 and does not feed
// the failure throttle, while plaintext logins never wait for a slot.
func TestLoginBcryptBudget(t *testing.T) {
	gin.SetMode(gin.TestMode)
	hash, err := bcrypt.GenerateFromPassword([]byte("example-admin-value"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if got := cap(loginBcryptSlots); got != 4 {
		t.Fatalf("bcrypt capacity = %d, want 4", got)
	}
	if got := len(loginBcryptSlots); got != 0 {
		t.Fatalf("bcrypt slots already in use: %d", got)
	}
	for range cap(loginBcryptSlots) {
		loginBcryptSlots <- struct{}{}
	}
	defer func() {
		for range cap(loginBcryptSlots) {
			<-loginBcryptSlots
		}
	}()

	h := NewHandler(string(hash), "example-jwt-key-0123456789abcdef0123456789")
	router := gin.New()
	router.POST("/bcrypt", h.Login)
	router.POST("/plaintext", NewHandler("example-admin-value", "example-jwt-key-0123456789abcdef0123456789").Login)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest(http.MethodPost, "/bcrypt", strings.NewReader(`{"password":"example-admin-value"}`)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		router.ServeHTTP(rec, req)
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("bcrypt request did not wait for capacity")
	case <-time.After(20 * time.Millisecond):
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("queued bcrypt request ignored cancellation")
	}
	if rec.Code != http.StatusRequestTimeout {
		t.Fatalf("canceled login status = %d, want 408", rec.Code)
	}
	if len(h.throttle.seen) != 0 {
		t.Fatal("cancellation counted as a failed password")
	}
	if got := len(loginBcryptSlots); got != cap(loginBcryptSlots) {
		t.Fatalf("canceled waiter changed occupied slots: %d", got)
	}

	plainReq := httptest.NewRequest(http.MethodPost, "/plaintext", strings.NewReader(`{"password":"example-admin-value"}`))
	plainReq.Header.Set("Content-Type", "application/json")
	plainRec := httptest.NewRecorder()
	router.ServeHTTP(plainRec, plainReq)
	if plainRec.Code != http.StatusOK {
		t.Fatalf("plaintext login status = %d: %s", plainRec.Code, plainRec.Body.String())
	}
}

func TestCompareLoginBcryptReleasesSlot(t *testing.T) {
	hash, err := bcrypt.GenerateFromPassword([]byte("example-password"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	for _, password := range []string{"example-password", "incorrect"} {
		err := compareLoginBcrypt(context.Background(), string(hash), password)
		if (err == nil) != (password == "example-password") {
			t.Fatalf("compareLoginBcrypt(%q) = %v", password, err)
		}
		if got := len(loginBcryptSlots); got != 0 {
			t.Fatalf("bcrypt slots leaked: %d", got)
		}
	}
}

package handler

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// R1: when cache cleanup fails AND restoring the old token also fails,
// the response must not claim the change was rolled back; it must say
// the token state is unconfirmed. Also: an unreadable existing token
// file stops the write before anything is overwritten.
func TestSetTokenRollbackFailureReportsUnconfirmed(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := openCFUsageTestDB(t)
	id := uuid.New()
	seedCFUsageAccount(t, db, id, "visible-tag")
	t.Setenv("CF_TOKEN_DIR", t.TempDir())
	if err := writeTokenFile(id, "old-token"); err != nil {
		t.Fatal(err)
	}
	putCFUsageCache(t, db, id, `{"account_tag":"visible-tag"}`)
	// During the cache delete, replace the (already rewritten) token
	// file with a directory so the rollback rename fails, and fail the
	// delete itself: the double fault from the audit.
	const cb = "r1_break_rollback"
	err := db.Callback().Delete().Before("gorm:delete").Register(cb, func(tx *gorm.DB) {
		if tx.Statement == nil || tx.Statement.Table != "configs" {
			return
		}
		_ = os.Remove(cfTokenPath(id))
		_ = os.Mkdir(cfTokenPath(id), 0o700)
		tx.AddError(errors.New("cache delete blocked"))
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Callback().Delete().Remove(cb) }()

	h := NewCFHandler(db)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Params = gin.Params{{Key: "id", Value: id.String()}}
	c.Request = httptest.NewRequest(http.MethodPost, "/token", strings.NewReader(`{"token":"CHANGE_ME"}`))
	c.Request.Header.Set("Content-Type", "application/json")
	h.SetToken(c)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if strings.Contains(body, "rolled back") {
		t.Fatalf("response claims rollback that did not happen: %s", body)
	}
	if !strings.Contains(body, "令牌状态未确认") {
		t.Fatalf("response must report unconfirmed token state: %s", body)
	}
}

func TestSetTokenUnreadableExistingStopsWrite(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := openCFUsageTestDB(t)
	id := uuid.New()
	seedCFUsageAccount(t, db, id, "visible-tag")
	t.Setenv("CF_TOKEN_DIR", t.TempDir())
	// A directory at the token path: reading it fails with a
	// non-NotExist error.
	if err := os.MkdirAll(cfTokenPath(id), 0o700); err != nil {
		t.Fatal(err)
	}
	h := NewCFHandler(db)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Params = gin.Params{{Key: "id", Value: id.String()}}
	c.Request = httptest.NewRequest(http.MethodPost, "/token", strings.NewReader(`{"token":"CHANGE_ME"}`))
	c.Request.Header.Set("Content-Type", "application/json")
	h.SetToken(c)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "令牌状态未确认") {
		t.Fatalf("response must report unconfirmed token state: %s", w.Body.String())
	}
	if info, err := os.Stat(cfTokenPath(id)); err != nil || !info.IsDir() {
		t.Fatalf("existing path must be untouched, info=%v err=%v", info, err)
	}
}

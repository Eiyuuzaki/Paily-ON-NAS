package handler

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// R11: UpdateAccount must reject an empty/whitespace name like
// CreateAccount does, and store the trimmed form.
func TestUpdateAccountNameValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "cf.db")),
		&gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.CFAccount{}, &model.Node{}); err != nil {
		t.Fatal(err)
	}
	acct := model.CFAccount{Name: "original", Role: "backup", Health: "unknown", Enabled: true}
	if err := db.Create(&acct).Error; err != nil {
		t.Fatal(err)
	}
	h := NewCFHandler(db)
	update := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Params = gin.Params{{Key: "id", Value: acct.ID.String()}}
		c.Request = httptest.NewRequest(http.MethodPut,
			"/api/v1/cf/accounts/"+acct.ID.String(), strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		h.UpdateAccount(c)
		return w
	}
	storedName := func() string {
		var got model.CFAccount
		if err := db.First(&got, "id = ?", acct.ID).Error; err != nil {
			t.Fatal(err)
		}
		return got.Name
	}
	for _, body := range []string{`{"name":""}`, `{"name":"   "}`} {
		if w := update(body); w.Code != http.StatusBadRequest {
			t.Fatalf("update %s: status=%d body=%s, want 400", body, w.Code, w.Body.String())
		}
		if got := storedName(); got != "original" {
			t.Fatalf("update %s: stored name=%q, want original", body, got)
		}
	}
	if w := update(`{"name":"  padded  "}`); w.Code != http.StatusOK {
		t.Fatalf("padded update: status=%d body=%s, want 200", w.Code, w.Body.String())
	}
	if got := storedName(); got != "padded" {
		t.Fatalf("stored name=%q, want trimmed %q", got, "padded")
	}
}

package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cfquota"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Audit F06: re-saving the same token or account_tag must not clear the
// usage cache; a real change still invalidates it.

func TestSetTokenSameValueKeepsUsageCacheF06(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := openCFUsageTestDB(t)
	id := uuid.New()
	seedCFUsageAccount(t, db, id, "visible-tag")
	t.Setenv("CF_TOKEN_DIR", t.TempDir())
	if err := writeTokenFile(id, "example-token"); err != nil {
		t.Fatal(err)
	}
	putCFUsageCache(t, db, id, `{"account_tag":"visible-tag","total_today":100,"quota_daily":100}`)
	h := NewCFHandler(db)
	call := func(value string) int {
		payload, err := json.Marshal(map[string]string{"token": value})
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Params = gin.Params{{Key: "id", Value: id.String()}}
		c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/cf/accounts/"+id.String()+"/token", bytes.NewReader(payload))
		c.Request.Header.Set("Content-Type", "application/json")
		h.SetToken(c)
		return w.Code
	}
	cacheCount := func() int {
		var n int
		db.Raw("SELECT count(*) FROM configs WHERE key=?", cfquota.CacheKey(id)).Scan(&n)
		return n
	}
	if got := call("example-token"); got != 200 {
		t.Fatalf("status: got %d, want %d", got, 200)
	}
	if got := cacheCount(); got != 1 {
		t.Fatalf("cache count: got %d, want %d", got, 1)
	}
	if got := call("other-token"); got != 200 {
		t.Fatalf("status: got %d, want %d", got, 200)
	}
	if got := cacheCount(); got != 0 {
		t.Fatalf("cache count: got %d, want %d", got, 0)
	}
}

func TestUpdateAccountSameTagKeepsUsageCacheF06(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "cf.db")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() {
		if err := sqlDB.Close(); err != nil {
			t.Fatal(err)
		}
	})
	if err := db.AutoMigrate(&model.CFAccount{}, &model.Node{}, &model.Config{}); err != nil {
		t.Fatal(err)
	}
	acct := model.CFAccount{Name: "example", Role: "backup", Health: "unknown", Enabled: true, AccountTag: "visible-tag"}
	if err := db.Create(&acct).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO configs (key,value) VALUES (?,?)", cfquota.CacheKey(acct.ID), "cached").Error; err != nil {
		t.Fatal(err)
	}
	h := NewCFHandler(db)
	call := func(tag string) int {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Params = gin.Params{{Key: "id", Value: acct.ID.String()}}
		c.Request = httptest.NewRequest(http.MethodPut, "/api/v1/cf/accounts/"+acct.ID.String(), strings.NewReader(`{"account_tag":"`+tag+`"}`))
		c.Request.Header.Set("Content-Type", "application/json")
		h.UpdateAccount(c)
		return w.Code
	}
	cacheCount := func() int64 {
		var count int64
		if err := db.Raw("SELECT count(*) FROM configs WHERE key=?", cfquota.CacheKey(acct.ID)).Scan(&count).Error; err != nil {
			t.Fatal(err)
		}
		return count
	}
	if got := call("visible-tag"); got != http.StatusOK {
		t.Fatalf("same-tag update status = %d, want %d", got, http.StatusOK)
	}
	if got := cacheCount(); got != 1 {
		t.Fatalf("cache count after same-tag update = %d, want 1", got)
	}
	if got := call("other-tag"); got != http.StatusOK {
		t.Fatalf("different-tag update status = %d, want %d", got, http.StatusOK)
	}
	if got := cacheCount(); got != 0 {
		t.Fatalf("cache count after different-tag update = %d, want 0", got)
	}
}

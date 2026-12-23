package handler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cfquota"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
)

func TestR14CreateAccountKeepsAccountTag(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "cf.db")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.CFAccount{}, &model.Node{}); err != nil {
		t.Fatal(err)
	}

	h := NewCFHandler(db)
	h.SetRebuildTrigger(func(context.Context) {})
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	body := `{"name":"acct","role":"main","account_tag":" tag-123 ","enabled":false}`
	c.Request = httptest.NewRequest(http.MethodPost, "/cf/accounts", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	h.CreateAccount(c)
	if w.Code != http.StatusOK {
		t.Fatalf("create status = %d body=%s", w.Code, w.Body.String())
	}
	var got model.CFAccount
	if err := db.First(&got, "name = ?", "acct").Error; err != nil {
		t.Fatal(err)
	}
	if got.AccountTag != "tag-123" {
		t.Fatalf("account_tag = %q, want %q", got.AccountTag, "tag-123")
	}
}

func TestR14ValidateNumericConfigsPerWorkerMaxZero(t *testing.T) {
	if err := validateNumericConfigs(map[string]string{"cf_per_worker_max": "0"}); err != nil {
		t.Fatalf("cf_per_worker_max=0 rejected: %v", err)
	}
}

func TestR14AccountUsageCacheTokenHashAndFuture(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "cf.db")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.CFAccount{}, &model.Config{}); err != nil {
		t.Fatal(err)
	}

	id := uuid.New()
	acc := model.CFAccount{ID: id, Name: "acct", Role: "main", AccountTag: "tag-1", Enabled: true}
	if err := db.Create(&acc).Error; err != nil {
		t.Fatal(err)
	}
	tokenDir := t.TempDir()
	t.Setenv("CF_TOKEN_DIR", tokenDir)
	tokenBytes := []byte("token-for-r14")
	if err := os.WriteFile(cfTokenPath(id), tokenBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	tokenSum := sha256.Sum256(tokenBytes)
	tokenHash := hex.EncodeToString(tokenSum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unexpected live fetch", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	oldBase := cfAPIBaseURL
	cfAPIBaseURL = srv.URL
	t.Cleanup(func() { cfAPIBaseURL = oldBase })

	cacheKey := cfquota.CacheKey(id)
	payload := `{"total_today":1,"quota_daily":100000,"account_tag":"tag-1"}`
	writeCache := func(t *testing.T, fetchedAt time.Time, usageDate, tokenHash string) {
		t.Helper()
		env, err := json.Marshal(map[string]any{
			"fetched_at": fetchedAt.UTC().Format(time.RFC3339Nano),
			"usage_date": usageDate,
			"payload":    json.RawMessage(payload),
			"token_hash": tokenHash,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Exec(
			"INSERT INTO configs (key, value, updated_at) VALUES (?, ?, ?) "+
				"ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at",
			cacheKey, string(env), time.Now(),
		).Error; err != nil {
			t.Fatal(err)
		}
	}
	today := time.Now().UTC().Format("2006-01-02")

	t.Run("matching token hash and today", func(t *testing.T) {
		writeCache(t, time.Now(), today, tokenHash)
		got, err := NewCFHandler(db).accountUsage(context.Background(), id, false)
		if err != nil {
			t.Fatalf("accountUsage with matching cache = %v", err)
		}
		if got["account_tag"] != "tag-1" {
			t.Fatalf("account_tag = %v, want tag-1", got["account_tag"])
		}
	})
	t.Run("stale token hash misses", func(t *testing.T) {
		oldSum := sha256.Sum256([]byte("old-token"))
		writeCache(t, time.Now(), today, hex.EncodeToString(oldSum[:]))
		if _, err := NewCFHandler(db).accountUsage(context.Background(), id, false); err == nil {
			t.Fatal("accountUsage accepted cache with mismatched token hash")
		}
	})
	t.Run("future fetched_at misses", func(t *testing.T) {
		writeCache(t, time.Now().Add(time.Hour), today, tokenHash)
		if _, err := NewCFHandler(db).accountUsage(context.Background(), id, false); err == nil {
			t.Fatal("accountUsage accepted cache with future fetched_at")
		}
	})
}

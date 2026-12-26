package handler

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cfquota"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func TestSetTokenCacheCleanupFailureRetry(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, prior := range []bool{true, false} {
		name := "without prior token"
		if prior {
			name = "with prior token"
		}
		t.Run(name, func(t *testing.T) {
			db := openCFUsageTestDB(t)
			id := uuid.New()
			seedCFUsageAccount(t, db, id, "visible-tag")
			t.Setenv("CF_TOKEN_DIR", t.TempDir())
			old := "old-token"
			if prior {
				if err := writeTokenFile(id, old); err != nil {
					t.Fatal(err)
				}
			}
			putCFUsageCache(t, db, id, `{"account_tag":"visible-tag"}`)
			if err := db.Exec(`CREATE TRIGGER fail_cf_usage_delete BEFORE DELETE ON configs WHEN OLD.key LIKE 'cf_usage_%' BEGIN SELECT RAISE(ABORT,'cache delete blocked'); END`).Error; err != nil {
				t.Fatal(err)
			}
			h := NewCFHandler(db)
			call := func() int {
				w := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(w)
				c.Params = gin.Params{{Key: "id", Value: id.String()}}
				c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/cf/accounts/"+id.String()+"/token", strings.NewReader(`{"token":"new-token"}`))
				c.Request.Header.Set("Content-Type", "application/json")
				h.SetToken(c)
				return w.Code
			}
			cacheCount := func() int {
				var n int
				if err := db.Raw("SELECT count(*) FROM configs WHERE key=?", cfquota.CacheKey(id)).Scan(&n).Error; err != nil {
					t.Fatal(err)
				}
				return n
			}
			if got := call(); got != http.StatusInternalServerError {
				t.Fatalf("first status = %d, want 500", got)
			}
			if got := cacheCount(); got != 1 {
				t.Fatalf("cache count after failure = %d, want 1", got)
			}
			token, err := os.ReadFile(cfTokenPath(id))
			if prior {
				if err != nil || strings.TrimSpace(string(token)) != old {
					t.Fatalf("rolled-back token = %q, err=%v", token, err)
				}
			} else if !os.IsNotExist(err) {
				t.Fatalf("token should be absent after rollback, got %q, err=%v", token, err)
			}
			if err := db.Exec("DROP TRIGGER fail_cf_usage_delete").Error; err != nil {
				t.Fatal(err)
			}
			if got := call(); got != http.StatusOK {
				t.Fatalf("retry status = %d, want 200", got)
			}
			if got := cacheCount(); got != 0 {
				t.Fatalf("cache count after retry = %d, want 0", got)
			}
			token, err = os.ReadFile(cfTokenPath(id))
			if err != nil || strings.TrimSpace(string(token)) != "new-token" {
				t.Fatalf("retried token = %q, err=%v", token, err)
			}
		})
	}
}

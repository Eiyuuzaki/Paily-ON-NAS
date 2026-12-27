package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cfquota"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func openCFUsageTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "cf_usage.sqlite")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.Exec(`CREATE TABLE cf_accounts (
		id text PRIMARY KEY, name text NOT NULL DEFAULT '', account_tag text NOT NULL DEFAULT '',
		enabled boolean NOT NULL DEFAULT true, note text NOT NULL DEFAULT '', updated_at datetime
	)`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TABLE configs (
		key text PRIMARY KEY, value text NOT NULL DEFAULT '', updated_at datetime
	)`).Error; err != nil {
		t.Fatal(err)
	}
	return db
}

func seedCFUsageAccount(t *testing.T, db *gorm.DB, id uuid.UUID, tag string) {
	t.Helper()
	if err := db.Exec(`INSERT INTO cf_accounts (id, name, account_tag, enabled) VALUES (?, ?, ?, ?)`,
		id.String(), "example account", tag, true).Error; err != nil {
		t.Fatal(err)
	}
}

func putCFUsageCache(t *testing.T, db *gorm.DB, id uuid.UUID, payload string) {
	t.Helper()
	value, err := json.Marshal(map[string]any{
		"fetched_at": time.Now().UTC(),
		"usage_date": time.Now().UTC().Format("2006-01-02"),
		"payload":    json.RawMessage(payload),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO configs (key, value) VALUES (?, ?)`, cfquota.CacheKey(id), string(value)).Error; err != nil {
		t.Fatal(err)
	}
}

func serveCFUsageAPI(t *testing.T, db *gorm.DB, visible []string, mutateOnGraphQL bool) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/client/v4/accounts":
			accounts := make([]map[string]string, 0, len(visible))
			for _, tag := range visible {
				accounts = append(accounts, map[string]string{"id": tag})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"result": accounts})
		case "/client/v4/graphql":
			if mutateOnGraphQL {
				if err := db.Model(&model.CFAccount{}).Where("id = ?", testCFUsageID).Update("account_tag", "changed-tag").Error; err != nil {
					t.Errorf("change binding in GraphQL fixture: %v", err)
				}
			}
			_, _ = w.Write([]byte(`{"data":{"viewer":{"accounts":[{"workersInvocationsAdaptive":[],"pagesFunctionsInvocationsAdaptiveGroups":[]}]}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

var testCFUsageID uuid.UUID

func TestAccountUsageAutomaticallyBindsAndCachesVisibleAccount(t *testing.T) {
	db := openCFUsageTestDB(t)
	id := uuid.New()
	testCFUsageID = id
	seedCFUsageAccount(t, db, id, "")
	t.Setenv("CF_TOKEN_DIR", t.TempDir())
	if err := writeTokenFile(id, "example-token"); err != nil {
		t.Fatal(err)
	}

	server := serveCFUsageAPI(t, db, []string{"visible-tag"}, false)
	oldBase := cfAPIBaseURL
	cfAPIBaseURL = server.URL
	t.Cleanup(func() { cfAPIBaseURL = oldBase })

	payload, err := NewCFHandler(db).accountUsage(t.Context(), id, true)
	if err != nil {
		t.Fatal(err)
	}
	if payload["account_tag"] != "visible-tag" {
		t.Fatalf("payload account_tag = %v, want visible-tag", payload["account_tag"])
	}
	var tag string
	if err := db.Raw(`SELECT account_tag FROM cf_accounts WHERE id = ?`, id.String()).Scan(&tag).Error; err != nil {
		t.Fatal(err)
	}
	if tag != "visible-tag" {
		t.Fatalf("DB binding = %q, want visible-tag", tag)
	}
	var cached string
	if err := db.Raw(`SELECT value FROM configs WHERE key = ?`, cfquota.CacheKey(id)).Scan(&cached).Error; err != nil {
		t.Fatal(err)
	}
	var entry struct {
		Payload map[string]any `json:"payload"`
	}
	if err := json.Unmarshal([]byte(cached), &entry); err != nil {
		t.Fatal(err)
	}
	if entry.Payload["account_tag"] != "visible-tag" {
		t.Fatalf("cached payload account_tag = %v", entry.Payload["account_tag"])
	}
}

func TestAccountUsageRejectsBindingChangedDuringGraphQLAndDoesNotCache(t *testing.T) {
	db := openCFUsageTestDB(t)
	id := uuid.New()
	testCFUsageID = id
	seedCFUsageAccount(t, db, id, "visible-tag")
	t.Setenv("CF_TOKEN_DIR", t.TempDir())
	if err := writeTokenFile(id, "example-token"); err != nil {
		t.Fatal(err)
	}

	server := serveCFUsageAPI(t, db, []string{"visible-tag"}, true)
	oldBase := cfAPIBaseURL
	cfAPIBaseURL = server.URL
	t.Cleanup(func() { cfAPIBaseURL = oldBase })

	if _, err := NewCFHandler(db).accountUsage(t.Context(), id, true); err == nil ||
		!strings.Contains(err.Error(), "changed during usage lookup") {
		t.Fatalf("expected binding-change error, got %v", err)
	}
	var count int
	if err := db.Raw(`SELECT count(*) FROM configs WHERE key LIKE 'cf_usage_%'`).Scan(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("binding change wrote %d usage cache rows", count)
	}
}

func TestAccountUsageUnboundMultipleAccountsDoesNotUseOldCache(t *testing.T) {
	db := openCFUsageTestDB(t)
	id := uuid.New()
	testCFUsageID = id
	seedCFUsageAccount(t, db, id, "")
	putCFUsageCache(t, db, id, `{"account_tag":"old-tag","total_today":7}`)
	t.Setenv("CF_TOKEN_DIR", t.TempDir())
	if err := writeTokenFile(id, "example-token"); err != nil {
		t.Fatal(err)
	}

	server := serveCFUsageAPI(t, db, []string{"first-tag", "second-tag"}, false)
	oldBase := cfAPIBaseURL
	cfAPIBaseURL = server.URL
	t.Cleanup(func() { cfAPIBaseURL = oldBase })

	payload, err := NewCFHandler(db).accountUsage(t.Context(), id, false)
	if err == nil || !strings.Contains(err.Error(), "set account_tag") {
		t.Fatalf("expected ambiguous-account error, got payload=%v err=%v", payload, err)
	}
	if payload != nil {
		t.Fatalf("returned old cached payload despite binding ambiguity: %v", payload)
	}
}

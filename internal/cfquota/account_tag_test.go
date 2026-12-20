package cfquota

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func openAccountTagQuotaTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "cfquota.sqlite")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.CFAccount{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TABLE configs (key text PRIMARY KEY, value text NOT NULL DEFAULT '')`).Error; err != nil {
		t.Fatal(err)
	}
	return db
}

func TestExhaustedAtRequiresMatchingAccountTag(t *testing.T) {
	db := openAccountTagQuotaTestDB(t)
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, accountTag, payloadTag string
		want                         bool
	}{
		{name: "mismatched tag", accountTag: "bound-tag", payloadTag: "other-tag"},
		// Missing account_tag is intentionally fail-open: an unknown or legacy
		// reading cannot be used to hide an account's nodes from distribution.
		{name: "missing payload tag is fail-open", accountTag: "bound-tag", payloadTag: ""},
		{name: "matching exhausted tag", accountTag: "bound-tag", payloadTag: "bound-tag", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := uuid.New()
			if err := db.Exec(`INSERT INTO cf_accounts (id, name, account_tag, enabled) VALUES (?, ?, ?, ?)`,
				id.String(), "example account", tc.accountTag, true).Error; err != nil {
				t.Fatal(err)
			}
			payload := map[string]any{"total_today": 100, "quota_daily": 100}
			if tc.payloadTag != "" {
				payload["account_tag"] = tc.payloadTag
			}
			body, err := json.Marshal(map[string]any{
				"fetched_at": now.Format(time.RFC3339Nano),
				"payload":    payload,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := db.Exec(`INSERT INTO configs (key, value) VALUES (?, ?)`, CacheKey(id), string(body)).Error; err != nil {
				t.Fatal(err)
			}
			got, err := exhaustedAt(db, now)
			if err != nil {
				t.Fatal(err)
			}
			_, exhausted := got[id]
			if exhausted != tc.want {
				t.Fatalf("exhausted=%v, want %v", exhausted, tc.want)
			}
		})
	}
}

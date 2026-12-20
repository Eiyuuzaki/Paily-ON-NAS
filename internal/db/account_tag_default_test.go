package db

import (
	"path/filepath"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func openAccountTagTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "account_tag.sqlite")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	return db
}

// ensureAccountTagDefault: legacy NULL rows become '' so the auto-bind CAS
// (`account_tag = ''`) matches them again; an explicit binding is preserved;
// a second run is a no-op.
func TestEnsureAccountTagDefaultBackfillsLegacyNulls(t *testing.T) {
	db := openAccountTagTestDB(t)
	if err := db.Exec(`CREATE TABLE cf_accounts (id text PRIMARY KEY, account_tag text)`).Error; err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		id  string
		tag any
	}{{"null-row", nil}, {"empty-row", ""}, {"bound-row", "TAG-EXPLICIT"}} {
		if err := db.Exec(`INSERT INTO cf_accounts (id, account_tag) VALUES (?, ?)`, row.id, row.tag).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := ensureAccountTagDefault(db); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"null-row": "", "empty-row": "", "bound-row": "TAG-EXPLICIT"}
	for id, w := range want {
		var got string
		if err := db.Raw(`SELECT account_tag FROM cf_accounts WHERE id = ?`, id).Scan(&got).Error; err != nil {
			t.Fatal(err)
		}
		if got != w {
			t.Errorf("%s account_tag = %q, want %q", id, got, w)
		}
	}
	var stillNull int64
	if err := db.Raw(`SELECT count(*) FROM cf_accounts WHERE account_tag IS NULL`).Scan(&stillNull).Error; err != nil {
		t.Fatal(err)
	}
	if stillNull != 0 {
		t.Fatalf("%d rows still NULL after backfill", stillNull)
	}
	if err := ensureAccountTagDefault(db); err != nil {
		t.Fatalf("second run must be idempotent: %v", err)
	}
}

// A fresh schema created from the model must carry NOT NULL DEFAULT '' so an
// INSERT that omits account_tag cannot reintroduce the NULL trap.
func TestAccountTagDefaultFromModel(t *testing.T) {
	db := openAccountTagTestDB(t)
	if err := db.AutoMigrate(&model.CFAccount{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO cf_accounts (id, name, enabled) VALUES (?, ?, ?)`,
		"11111111-1111-1111-1111-111111111111", "example", true).Error; err != nil {
		t.Fatalf("insert omitting account_tag failed: %v", err)
	}
	var got string
	if err := db.Raw(`SELECT account_tag FROM cf_accounts WHERE name = ?`, "example").Scan(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got != "" {
		t.Fatalf("omitted account_tag = %q, want empty string", got)
	}
	var notNull int
	if err := db.Raw(`SELECT "notnull" FROM pragma_table_info('cf_accounts') WHERE name = 'account_tag'`).Scan(&notNull).Error; err != nil {
		t.Fatal(err)
	}
	if notNull != 1 {
		t.Fatalf("account_tag notnull = %d, want 1", notNull)
	}
}

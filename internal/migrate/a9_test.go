package migrate

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

func TestReadRowsNormalizesMissingSourceOriginDefault(t *testing.T) {
	tests := []struct {
		name        string
		columns     string
		insertQuery string
	}{
		{
			name:        "four columns",
			columns:     `id text primary key, type text, content text, status text`,
			insertQuery: `INSERT INTO sources (id, type, content, status) VALUES ('11111111-1111-1111-1111-111111111111', 'subscribe', 'payload', 'active')`,
		},
		{
			name:        "eight columns",
			columns:     `id text primary key, type text, identifier text, info text, content text, status text, ignore_dead boolean, priority integer`,
			insertQuery: `INSERT INTO sources (id, type, identifier, info, content, status, ignore_dead, priority) VALUES ('11111111-1111-1111-1111-111111111111', 'subscribe', '', '', 'payload', 'active', false, 0)`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := openA9TestSQLite(t)
			if err := db.Exec("CREATE TABLE sources (" + tt.columns + ")").Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Exec(tt.insertQuery).Error; err != nil {
				t.Fatal(err)
			}

			var rows []model.Source
			if err := readRows(db, "sources", &rows); err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 {
				t.Fatalf("read %d rows, want 1", len(rows))
			}
			if rows[0].Origin != "free-list" {
				t.Fatalf("Origin = %q, want %q", rows[0].Origin, "free-list")
			}
			target := rows[0]
			target.Origin = "free-list"
			if !sameSourceContent(rows[0], target) {
				t.Fatal("normalized source row should match target with default Origin")
			}
		})
	}
}

func TestReadRowsPreservesExplicitSourceOrigin(t *testing.T) {
	db := openA9TestSQLite(t)
	if err := db.Exec(`CREATE TABLE sources (
		id text primary key, type text, content text, status text, origin text
	)`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO sources (id, type, content, status, origin)
		VALUES ('11111111-1111-1111-1111-111111111111', 'subscribe', 'payload', 'active', 'self-built')`).Error; err != nil {
		t.Fatal(err)
	}

	var rows []model.Source
	if err := readRows(db, "sources", &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("read %d rows, want 1", len(rows))
	}
	if rows[0].Origin != "self-built" {
		t.Fatalf("Origin = %q, want explicit value %q", rows[0].Origin, "self-built")
	}
	target := rows[0]
	target.Origin = "free-list"
	if sameSourceContent(rows[0], target) {
		t.Fatal("explicit origin self-built should conflict with target origin free-list")
	}
}

func openA9TestSQLite(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "source.db")), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return db
}

func TestDefaultFieldValueStringExpressionDefault(t *testing.T) {
	for _, value := range []string{"now()", "gen_random_uuid()"} {
		if got, ok := defaultFieldValue(reflect.TypeOf(""), value); ok {
			t.Errorf("defaultFieldValue(%q) = (%v, true), want ok=false", value, got)
		}
	}
	got, ok := defaultFieldValue(reflect.TypeOf(""), "free-list")
	if !ok || got.String() != "free-list" {
		t.Errorf("defaultFieldValue(%q) = (%v, %v), want (%q, true)", "free-list", got, ok, "free-list")
	}
}

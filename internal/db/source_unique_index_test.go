package db

import (
	"strings"
	"testing"
)

// MF-7: a failed duplicate preflight must fail startup rather than being
// mistaken for an empty result and proceeding to index creation.
func TestEnsureSourceUniqueIndexReturnsPreflightError(t *testing.T) {
	db := openAccountTagTestDB(t)
	// Deliberately do not create sources.
	err := ensureSourceUniqueIndex(db, "")
	if err == nil {
		t.Fatal("missing sources table: want preflight error, got nil")
	}
	if !strings.Contains(err.Error(), "check duplicate sources before unique index") {
		t.Fatalf("want duplicate preflight error, got %v", err)
	}
}

// Existing duplicates are an operator-repair condition: retain the rows,
// skip the unique index, and allow startup to continue.
func TestEnsureSourceUniqueIndexPreservesDuplicateGroups(t *testing.T) {
	db := openAccountTagTestDB(t)
	if err := db.Exec(`CREATE TABLE sources (type text, content_hash text)`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(
		`INSERT INTO sources (type, content_hash) VALUES (?, ?), (?, ?)`,
		"subscription", "example-content-hash",
		"subscription", "example-content-hash",
	).Error; err != nil {
		t.Fatal(err)
	}

	if err := ensureSourceUniqueIndex(db, ""); err != nil {
		t.Fatalf("existing duplicate group should degrade gracefully: %v", err)
	}

	var rows int64
	if err := db.Raw(`SELECT count(*) FROM sources`).Scan(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if rows != 2 {
		t.Fatalf("source rows = %d, want 2 preserved rows", rows)
	}

	var indexes int64
	if err := db.Raw(
		`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND tbl_name = 'sources'`,
	).Scan(&indexes).Error; err != nil {
		t.Fatal(err)
	}
	if indexes != 0 {
		t.Fatalf("source indexes = %d, want no index while duplicates exist", indexes)
	}
}

package migrate

import (
	"path/filepath"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// F12: an old table that HAS the origin column but stores NULL must
// normalize to the model default on read, so re-migrating against a
// target that stored free-list is identical, not a phantom conflict.
// An explicit paid-airport still conflicts with free-list.
func TestReadRowsNullOriginNormalizesToDefault(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "old.sqlite")),
		&gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.Exec(`CREATE TABLE sources (
		id TEXT PRIMARY KEY, type TEXT, identifier TEXT, info TEXT,
		content TEXT, content_hash TEXT, status TEXT, ignore_dead INTEGER,
		origin TEXT, priority INTEGER, upload INTEGER, download INTEGER,
		total INTEGER, expire INTEGER, usage_epoch TEXT,
		created_at DATETIME, updated_at DATETIME)`).Error; err != nil {
		t.Fatal(err)
	}
	nullID, paidID := uuid.New(), uuid.New()
	for _, row := range []struct {
		id      uuid.UUID
		origin  any
		content string
	}{{nullID, nil, "x-null"}, {paidID, "paid-airport", "x-paid"}} {
		if err := db.Exec(`INSERT INTO sources (id, type, content, status, origin, priority)
			VALUES (?, 'node', ?, NULL, ?, 0)`, row.id.String(), row.content, row.origin).Error; err != nil {
			t.Fatal(err)
		}
	}
	var sources []model.Source
	if err := readRows(db, "sources", &sources); err != nil {
		t.Fatal(err)
	}
	byID := map[uuid.UUID]model.Source{}
	for _, s := range sources {
		byID[s.ID] = s
	}
	if got := byID[nullID].Origin; got != "free-list" {
		t.Fatalf("NULL origin read as %q, want free-list", got)
	}
	if got := byID[nullID].Status; got != "active" {
		t.Fatalf("NULL status read as %q, want active", got)
	}
	if got := byID[paidID].Origin; got != "paid-airport" {
		t.Fatalf("explicit origin read as %q, want paid-airport", got)
	}
	// Re-migration against a target holding the defaults: no conflict.
	target := []model.Source{
		{ID: nullID, Type: "node", Content: "x-null", Status: "active", Origin: "free-list"},
		{ID: paidID, Type: "node", Content: "x-paid", Status: "active", Origin: "free-list"},
	}
	conflicts, skipped := compareSources(sources, target)
	if len(skipped) != 1 || skipped[0] != nullID.String() {
		t.Fatalf("skipped = %v, want only the NULL-origin row", skipped)
	}
	if len(conflicts) != 1 || conflicts[0] != paidID.String() {
		t.Fatalf("conflicts = %v, want only the explicit paid-airport row", conflicts)
	}
	// Legacy target with empty origin vs source default: also identical.
	legacy := []model.Source{{ID: nullID, Type: "node", Content: "x-null", Status: "", Origin: ""}}
	conflicts, skipped = compareSources([]model.Source{byID[nullID]}, legacy)
	if len(conflicts) != 0 || len(skipped) != 1 {
		t.Fatalf("legacy empty target: conflicts=%v skipped=%v, want no conflict", conflicts, skipped)
	}
}

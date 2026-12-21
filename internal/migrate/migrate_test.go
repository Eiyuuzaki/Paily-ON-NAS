package migrate

import (
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestReadOnlyDSN(t *testing.T) {
	for _, path := range []string{
		filepath.Join(t.TempDir(), "example source#data.sqlite"),
		filepath.Join("example directory", "example source#data.sqlite"),
	} {
		t.Run(path, func(t *testing.T) {
			dsn, err := readOnlyDSN(path)
			if err != nil {
				t.Fatal(err)
			}
			uri, err := url.Parse(dsn)
			if err != nil {
				t.Fatal(err)
			}
			absolute, err := filepath.Abs(path)
			if err != nil {
				t.Fatal(err)
			}
			wantPath := filepath.ToSlash(absolute)
			if !strings.HasPrefix(wantPath, "/") {
				wantPath = "/" + wantPath
			}
			if uri.Scheme != "file" || uri.Host != "" || uri.Path != wantPath || uri.Fragment != "" {
				t.Fatalf("unexpected URI: %#v", uri)
			}
			if uri.RawQuery != "mode=ro" {
				t.Fatalf("unexpected query: %q", uri.RawQuery)
			}
			if !strings.Contains(dsn, "%20") || !strings.Contains(dsn, "%23") {
				t.Fatalf("path not escaped: %q", dsn)
			}
		})
	}
	if _, err := readOnlyDSN(""); err == nil {
		t.Fatal("empty path must fail")
	}
}

func TestConfigConflicts(t *testing.T) {
	src := []model.Config{
		{Key: "example-b", Value: "example-new"},
		{Key: "example-a", Value: "example-same"},
		{Key: "example-c", Value: "example-absent"},
	}
	if got := configConflicts(src, nil); len(got) != 0 {
		t.Fatalf("empty target conflicts: %v", got)
	}
	dst := []model.Config{
		{Key: "example-a", Value: "example-same", Description: "different docs are not a conflict"},
		{Key: "example-b", Value: "example-old"},
		{Key: "example-target-only", Value: "example-other"},
	}
	if got := configConflicts(src, dst); !slices.Equal(got, []string{"example-b"}) {
		t.Fatalf("conflicts = %v, want [example-b]", got)
	}
}

func TestFormatConflictsAndDisplayLimit(t *testing.T) {
	var src, dst []model.FormatConfig
	var want []string
	for i := 11; i >= 0; i-- {
		name := fmt.Sprintf("example-%02d", i)
		src = append(src, model.FormatConfig{FormatName: name, Config: "example-new"})
		dst = append(dst, model.FormatConfig{FormatName: name, Config: "example-old"})
		want = append(want, name)
	}
	slices.Sort(want)
	got := formatConflicts(src, dst)
	if !slices.Equal(got, want) {
		t.Fatalf("conflicts = %v, want %v", got, want)
	}
	message := conflictError("format_configs", got).Error()
	if !strings.Contains(message, "total 12, showing 10") || !strings.Contains(message, "先迁移、后启动") {
		t.Fatalf("missing conflict summary or advice: %s", message)
	}
	for i, key := range want {
		if strings.Contains(message, key) != (i < 10) {
			t.Fatalf("incorrect display limit for %q: %s", key, message)
		}
	}
	if err := conflictError("configs", nil); err != nil {
		t.Fatalf("empty conflict error: %v", err)
	}
}

// A legacy source database (no content_hash column) must still read through
// the read-only DSN, and writes against that handle must fail.
func TestReadRowsLegacySchemaReadOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "example legacy.sqlite")
	wdb, err := gorm.Open(sqlite.Open(path), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	if err := wdb.Exec(`CREATE TABLE sources (
		id TEXT PRIMARY KEY, type TEXT NOT NULL, identifier TEXT, info TEXT,
		content TEXT NOT NULL, status TEXT NOT NULL, created_at DATETIME, updated_at DATETIME)`).Error; err != nil {
		t.Fatal(err)
	}
	id := uuid.New()
	if err := wdb.Exec(`INSERT INTO sources (id, type, content, status) VALUES (?, 'subscribe', 'https://example.invalid/feed', 'active')`, id.String()).Error; err != nil {
		t.Fatal(err)
	}
	if sqlDB, err := wdb.DB(); err == nil {
		sqlDB.Close()
	}

	dsn, err := readOnlyDSN(path)
	if err != nil {
		t.Fatal(err)
	}
	rdb, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if sqlDB, err := rdb.DB(); err == nil {
			sqlDB.Close()
		}
	}()
	var sources []model.Source
	if err := readRows(rdb, "sources", &sources); err != nil {
		t.Fatal(err)
	}
	if len(sources) != 1 || sources[0].ID != id || sources[0].Content != "https://example.invalid/feed" {
		t.Fatalf("legacy read = %+v", sources)
	}
	if err := rdb.Exec(`INSERT INTO sources (id, type, content, status) VALUES ('x', 'node', 'y', 'active')`).Error; err == nil {
		t.Fatal("read-only handle accepted a write")
	}
}

func TestDedupeSources(t *testing.T) {
	a := model.Source{ID: uuid.New(), Type: "subscribe", Content: "https://example.invalid/a"}
	a.ContentHash = model.ContentHashFor(a.Content)
	dup := model.Source{ID: uuid.New(), Type: "subscribe", Content: a.Content, ContentHash: a.ContentHash}
	b := model.Source{ID: uuid.New(), Type: "node", Content: a.Content, ContentHash: a.ContentHash}
	got, err := dedupeSources([]model.Source{a, dup, b})
	if err != nil {
		t.Fatal(err)
	}
	// Identical duplicates keep the lowest ID deterministically, whatever
	// order the source read returned.
	wantKept := a
	if dup.ID.String() < a.ID.String() {
		wantKept = dup
	}
	if len(got) != 2 {
		t.Fatalf("deduped = %+v", got)
	}
	found := false
	for _, s := range got {
		if s.Type == a.Type && s.ID == wantKept.ID {
			found = true
		}
		if s.Type == b.Type && s.ID != b.ID {
			t.Fatalf("deduped = %+v", got)
		}
	}
	if !found {
		t.Fatalf("deduped = %+v, want lowest-ID duplicate kept", got)
	}
}

func TestDedupeSourcesRejectsConflictingFields(t *testing.T) {
	a := model.Source{ID: uuid.New(), Type: "subscribe", Content: "https://example.invalid/a", Identifier: "one"}
	a.ContentHash = model.ContentHashFor(a.Content)
	b := a
	b.ID = uuid.New()
	b.Identifier = "two"
	b.Priority = 2

	_, err := dedupeSources([]model.Source{a, b})
	if err == nil {
		t.Fatal("conflicting duplicates must stop the migration")
	}
	for _, want := range []string{a.ID.String(), b.ID.String(), "Identifier", "Priority"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("dedupe error = %v, want it to name %q", err, want)
		}
	}
}

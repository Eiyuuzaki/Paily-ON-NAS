package migrate

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/pgtest"
	"github.com/Eiyuuzaki/paily-on-nas/internal/source"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestPostgresImportObservationWindow(t *testing.T) {
	// Both databases belong to this test. Run opens its own destination
	// connection, using only the disposable cluster provided by pgtest.
	dst := pgtest.Open(t)
	path := filepath.Join(t.TempDir(), "legacy.sqlite")
	src, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := src.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	if err := src.AutoMigrate(&model.Config{}, &model.Sponsor{}, &model.FormatConfig{}); err != nil {
		t.Fatal(err)
	}
	if err := src.Exec(`CREATE TABLE sources (
		id TEXT PRIMARY KEY, type TEXT NOT NULL, identifier TEXT, info TEXT,
		content TEXT NOT NULL, status TEXT NOT NULL, created_at DATETIME, updated_at DATETIME)`).Error; err != nil {
		t.Fatal(err)
	}
	id := uuid.New()
	old := time.Now().UTC().Add(-30 * 24 * time.Hour).Truncate(time.Second)
	if err := src.Exec(`INSERT INTO sources (id,type,content,status,created_at,updated_at)
		VALUES (?,'subscribe','https://import.example/feed','active',?,?)`, id, old, old).Error; err != nil {
		t.Fatal(err)
	}
	if err := pool.Close(); err != nil {
		t.Fatal(err)
	}
	firstStart := time.Now().UTC().Truncate(time.Microsecond)
	var boundary time.Time
	for i := 0; i < 2; i++ {
		if err := Run(path, dst.Dialector.(*postgres.Dialector).DSN); err != nil {
			t.Fatalf("configuration import %d failed (%T)", i+1, err)
		}
		var got model.Source
		if err := dst.First(&got, "id = ?", id).Error; err != nil {
			t.Fatal(err)
		}
		if !got.CreatedAt.Equal(old) || got.ContentChangedAt == nil || got.ContentChangedAt.Before(firstStart) {
			t.Fatal("import must preserve creation time and start a new observation window")
		}
		if i > 0 && !got.ContentChangedAt.Equal(boundary) {
			t.Fatal("repeat import restarted an existing observation window")
		}
		boundary = *got.ContentChangedAt
		if dead, err := source.CheckFetchDead(t.Context(), dst, id); err != nil || dead {
			t.Fatalf("new import dead=%v err=%v", dead, err)
		}
	}
}

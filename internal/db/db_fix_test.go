package db

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/config"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
)

// Verify 8-4: an empty format name must not reach the database at all —
// the old struct condition dropped the filter and First read another
// format's row.
func TestSeedFormatConfigRejectsEmptyName(t *testing.T) {
	db := dbtest.Open(t) // no steps: any query fails the test
	SeedFormatConfig(db, "", []byte(`{"template":"example"}`))
}

// Verify 8-7: an absurd ConnMaxLifetimeMinutes must clamp instead of
// overflowing time.Duration.
func TestConnectionPoolSettingsClampsLifetime(t *testing.T) {
	cfg := &config.Config{}
	cfg.Database.Type = "postgres"
	cfg.Database.ConnMaxLifetimeMinutes = 1 << 60
	_, _, lifetime := connectionPoolSettings(cfg)
	want := time.Duration(60*24*365*10) * time.Minute
	if lifetime != want {
		t.Fatalf("lifetime = %v, want clamped %v", lifetime, want)
	}
	cfg.Database.ConnMaxLifetimeMinutes = 45
	_, _, lifetime = connectionPoolSettings(cfg)
	if lifetime != 45*time.Minute {
		t.Fatalf("lifetime = %v, want 45m", lifetime)
	}
}

// Cross-review M3: the source unique index must be inside the INVALID
// patrol set — outside it, a cancelled CONCURRENTLY build left the index
// INVALID forever and dedup silently fell back to check-then-insert.
func TestPatrolIndexesIncludeSourceUniqueIndex(t *testing.T) {
	indexes := patrolIndexes()
	seen := make(map[string]struct{}, len(indexes))
	found := false
	for _, ix := range indexes {
		if _, exists := seen[ix.name]; exists {
			t.Fatalf("patrolIndexes contains duplicate index name %q", ix.name)
		}
		seen[ix.name] = struct{}{}
		if ix.name != "idx_sources_type_content_hash" {
			continue
		}
		found = true
		if ix.table != "sources" {
			t.Fatalf("source unique index has table %q, want %q", ix.table, "sources")
		}
		if !strings.Contains(ix.ddl, "CREATE UNIQUE INDEX") {
			t.Fatalf("source unique index DDL %q does not contain CREATE UNIQUE INDEX", ix.ddl)
		}
		if !strings.Contains(ix.ddl, "CONCURRENTLY") {
			t.Fatalf("source unique index DDL %q does not contain CONCURRENTLY", ix.ddl)
		}
	}
	if !found {
		t.Fatal("patrolIndexes does not contain idx_sources_type_content_hash")
	}
}

// Reaudit5 concurrency L6: sqlite clamps the pool to one connection even
// with the PostgreSQL example values, and a plain-path DSN gains WAL +
// busy_timeout pragmas.
func TestSQLitePoolClampAndDSNPragmas(t *testing.T) {
	cfg := &config.Config{}
	cfg.Database.Type = "sqlite"
	cfg.Database.MaxOpenConns = 6
	cfg.Database.MaxIdleConns = 2
	open, idle, _ := connectionPoolSettings(cfg)
	if open != 1 || idle != 1 {
		t.Fatalf("sqlite pool = %d/%d, want 1/1", open, idle)
	}
	if got := sqliteDSN("paily.db"); got != "paily.db?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)" {
		t.Fatalf("sqliteDSN plain = %q", got)
	}
	if got := sqliteDSN("file:paily.db?cache=shared"); !strings.Contains(got, "cache=shared&_pragma=busy_timeout(10000)") {
		t.Fatalf("sqliteDSN with params = %q", got)
	}
	if got := sqliteDSNNoWAL("paily.db"); got != "paily.db?_pragma=busy_timeout(10000)" {
		t.Fatalf("sqliteDSNNoWAL plain = %q", got)
	}
	custom := "file:paily.db?_pragma=busy_timeout(500)&_pragma=journal_mode(DELETE)"
	if got := sqliteDSN(custom); got != custom {
		t.Fatalf("sqliteDSN rewrote operator pragmas: %q", got)
	}
	upper := "file:paily.db?_pragma=BUSY_TIMEOUT(500)&_pragma=JOURNAL_MODE(DELETE)"
	if sqliteDSN(upper) != upper || sqliteDSNNoWAL(upper) != upper {
		t.Fatal("SQLite pragma names are case-insensitive")
	}
}

func TestSQLiteOptionalWALAtOpen(t *testing.T) {
	// A read-only connection can open this database but cannot switch its
	// journal mode. This fails during driver initialization, before a Ping.
	dsn := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "journal.db"))
	seed := openSQLiteConfigsDB(t, dsn)
	pool, err := seed.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.Close(); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{}
	cfg.Database.Type = "sqlite"
	cfg.Database.DSN = dsn + "?mode=ro"
	db, err := openDatabase(cfg)
	if err != nil {
		t.Fatalf("implicit WAL should fall back at open: %v", err)
	}
	conn, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	var timeout int
	if err := conn.QueryRow("PRAGMA busy_timeout").Scan(&timeout); err != nil || timeout != 10000 {
		t.Fatalf("busy_timeout after fallback=%d, err=%v", timeout, err)
	}
	cfg.Database.DSN += "&_pragma=journal_mode(WAL)"
	if _, err := openDatabase(cfg); err == nil {
		t.Fatal("an explicit journal mode must not be silently dropped")
	}
}

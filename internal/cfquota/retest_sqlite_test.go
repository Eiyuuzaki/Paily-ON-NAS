package cfquota

import (
	"fmt"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Real SQLite read-back tests for the retest queue writes. The dbtest
// scripts in retest_test.go pin SQL shapes but never observe the values
// written; these tests assert the stored queue/claim/published values.

func newRetestSQLite(t *testing.T) *gorm.DB {
	t.Helper()

	db, err := gorm.Open(
		sqlite.Open("file::memory:?cache=shared"),
		&gorm.Config{Logger: logger.Discard},
	)
	if err != nil {
		t.Fatalf("open sqlite database: %v", err)
	}

	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite database: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)

	t.Cleanup(func() {
		_ = sqlDB.Close()
	})

	statements := []string{
		`CREATE TABLE configs (
			key TEXT PRIMARY KEY,
			value TEXT,
			updated_at DATETIME
		)`,
		`CREATE TABLE cf_accounts (
			id TEXT PRIMARY KEY,
			account_tag TEXT NOT NULL DEFAULT '',
			enabled BOOLEAN
		)`,
		`CREATE TABLE nodes (
			id TEXT PRIMARY KEY,
			cf_account_id TEXT,
			archived_at DATETIME
		)`,
	}
	for _, statement := range statements {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatalf("create sqlite schema: %v", err)
		}
	}

	return db
}

func readConfig(t *testing.T, db *gorm.DB, key string) string {
	t.Helper()

	var value string
	if err := db.Raw(
		"SELECT value FROM configs WHERE key = ?",
		key,
	).Scan(&value).Error; err != nil {
		t.Fatalf("read config %q: %v", key, err)
	}
	return value
}

func mustRetestUUID(t *testing.T, value string) uuid.UUID {
	t.Helper()

	id, err := uuid.Parse(value)
	if err != nil {
		t.Fatalf("parse UUID %q: %v", value, err)
	}
	return id
}

func insertRetestConfig(t *testing.T, db *gorm.DB, key, value string) {
	t.Helper()

	if err := db.Exec(
		"INSERT INTO configs (key, value, updated_at) VALUES (?, ?, NULL)",
		key,
		value,
	).Error; err != nil {
		t.Fatalf("insert config %q: %v", key, err)
	}
}

func insertRetestAccount(t *testing.T, db *gorm.DB, id uuid.UUID) {
	t.Helper()

	if err := db.Exec(
		"INSERT INTO cf_accounts (id, account_tag, enabled) VALUES (?, ?, 1)",
		id.String(), "tag-"+id.String(),
	).Error; err != nil {
		t.Fatalf("insert account %s: %v", id, err)
	}
}

func TestStoreRetestWritesDeduplicatedUnionSQLite(t *testing.T) {
	db := newRetestSQLite(t)

	a := mustRetestUUID(t, "00000000-0000-0000-0000-000000000001")
	b := mustRetestUUID(t, "00000000-0000-0000-0000-000000000002")
	c := mustRetestUUID(t, "00000000-0000-0000-0000-000000000003")

	insertRetestConfig(t, db, RetestKey, formatIDs(map[uuid.UUID]struct{}{a: {}, b: {}}))

	if err := storeRetest(db, []uuid.UUID{b, c}); err != nil {
		t.Fatalf("first storeRetest: %v", err)
	}

	want := formatIDs(map[uuid.UUID]struct{}{a: {}, b: {}, c: {}})
	if got := readConfig(t, db, RetestKey); got != want {
		t.Fatalf("retest queue after first store = %q, want %q", got, want)
	}

	// This mutation relationship is intentional: if storeRetest regresses to
	// append without deduplication, the second write becomes "a,b,c,c".
	if err := storeRetest(db, []uuid.UUID{c}); err != nil {
		t.Fatalf("second storeRetest: %v", err)
	}

	if got := readConfig(t, db, RetestKey); got != want {
		t.Fatalf("retest queue after duplicate store = %q, want %q", got, want)
	}
}

func TestClaimAndConsumeRetestWriteComputedValuesSQLite(t *testing.T) {
	db := newRetestSQLite(t)

	tested := mustRetestUUID(t, "00000000-0000-0000-0000-000000000011")
	untested := mustRetestUUID(t, "00000000-0000-0000-0000-000000000012")
	nodeLess := mustRetestUUID(t, "00000000-0000-0000-0000-000000000013")
	deleted := mustRetestUUID(t, "00000000-0000-0000-0000-000000000014")
	later := mustRetestUUID(t, "00000000-0000-0000-0000-000000000015")

	testedNodeID := mustRetestUUID(t, "00000000-0000-0000-0000-000000000021")
	untestedNodeID := mustRetestUUID(t, "00000000-0000-0000-0000-000000000022")
	nodeLessNodeID := mustRetestUUID(t, "00000000-0000-0000-0000-000000000023")

	insertRetestAccount(t, db, tested)
	insertRetestAccount(t, db, untested)
	insertRetestAccount(t, db, nodeLess)

	if err := db.Exec(
		`INSERT INTO nodes (id, cf_account_id, archived_at)
		 VALUES (?, ?, NULL), (?, ?, NULL), (?, ?, ?)`,
		testedNodeID.String(),
		tested.String(),
		untestedNodeID.String(),
		untested.String(),
		nodeLessNodeID.String(),
		nodeLess.String(),
		time.Now().UTC(),
	).Error; err != nil {
		t.Fatalf("insert nodes: %v", err)
	}

	snapshot := formatIDs(map[uuid.UUID]struct{}{tested: {}, untested: {}, nodeLess: {}, deleted: {}})
	if err := ClaimRetest(db, "edge", snapshot); err != nil {
		t.Fatalf("ClaimRetest: %v", err)
	}

	claimKey := RetestClaimKey("edge")
	if got := readConfig(t, db, claimKey); got != snapshot {
		t.Fatalf("retest claim after claim = %q, want %q", got, snapshot)
	}

	insertRetestConfig(
		t,
		db,
		RetestKey,
		formatIDs(map[uuid.UUID]struct{}{tested: {}, untested: {}, nodeLess: {}, deleted: {}, later: {}}),
	)

	if err := ConsumeRetest(db, "edge", []uuid.UUID{testedNodeID}); err != nil {
		t.Fatalf("ConsumeRetest: %v", err)
	}

	wantQueue := formatIDs(map[uuid.UUID]struct{}{untested: {}, later: {}})
	if got := readConfig(t, db, RetestKey); got != wantQueue {
		t.Fatalf("retest queue after consume = %q, want %q", got, wantQueue)
	}
	if got := readConfig(t, db, claimKey); got != "" {
		t.Fatalf("retest claim after consume = %q, want empty value", got)
	}
}

func TestPublishExhaustedWritesReleasedToRetestQueueSQLite(t *testing.T) {
	db := newRetestSQLite(t)

	x := mustRetestUUID(t, "00000000-0000-0000-0000-000000000031")
	y := mustRetestUUID(t, "00000000-0000-0000-0000-000000000032")
	z := mustRetestUUID(t, "00000000-0000-0000-0000-000000000033")

	insertRetestAccount(t, db, x)
	insertRetestAccount(t, db, y)

	now := time.Now().UTC()
	today := now.Format("2006-01-02")

	// Keep the fetched timestamp within the current UTC day while avoiding a
	// future timestamp when this test runs during the first hour after midnight.
	fetchedAt := now
	firstHour := time.Date(now.Year(), now.Month(), now.Day(), 1, 0, 0, 0, time.UTC)
	if firstHour.Before(fetchedAt) {
		fetchedAt = firstHour
	}
	fetchedAtValue := fetchedAt.Format(time.RFC3339)

	usage := func(totalToday int, tag string) string {
		return fmt.Sprintf(
			`{"fetched_at":%q,"payload":{"total_today":%d,"quota_daily":100,"account_tag":%q}}`,
			fetchedAtValue,
			totalToday,
			tag,
		)
	}

	insertRetestConfig(t, db, IDsKey, formatIDs(map[uuid.UUID]struct{}{x: {}, y: {}}))
	insertRetestConfig(t, db, DayKey, today)
	insertRetestConfig(t, db, CacheKey(x), usage(50, "tag-"+x.String()))
	insertRetestConfig(t, db, CacheKey(y), usage(100, "tag-"+y.String()))
	insertRetestConfig(t, db, RetestKey, formatIDs(map[uuid.UUID]struct{}{z: {}}))

	tx := db.Begin()
	if tx.Error != nil {
		t.Fatalf("begin publish transaction: %v", tx.Error)
	}

	result, err := PublishExhausted(tx)
	if err != nil {
		_ = tx.Rollback()
		t.Fatalf("publish exhausted: %v", err)
	}

	if len(result.Released) != 1 || result.Released[0] != x {
		t.Fatalf("released accounts = %#v, want [%s]", result.Released, x)
	}
	if len(result.Added) != 0 {
		t.Fatalf("added accounts = %#v, want empty", result.Added)
	}

	if err := tx.Commit().Error; err != nil {
		t.Fatalf("commit publish transaction: %v", err)
	}

	if got := readConfig(t, db, IDsKey); got != formatIDs(map[uuid.UUID]struct{}{y: {}}) {
		t.Fatalf("exhausted IDs = %q, want %q", got, formatIDs(map[uuid.UUID]struct{}{y: {}}))
	}
	if got := readConfig(t, db, DayKey); got != today {
		t.Fatalf("exhausted day = %q, want %q", got, today)
	}
	if got := readConfig(t, db, RetestKey); got != formatIDs(map[uuid.UUID]struct{}{x: {}, z: {}}) {
		t.Fatalf("retest queue = %q, want %q", got, formatIDs(map[uuid.UUID]struct{}{x: {}, z: {}}))
	}
}

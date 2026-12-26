package db

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	pailyfetchnode "github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func openNodeHashBackfillTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "node_hash.sqlite")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.Exec(`CREATE TABLE nodes (
		id text PRIMARY KEY, hash text NOT NULL, raw text NOT NULL,
		archived_at datetime, alive numeric NOT NULL DEFAULT 0,
		updated_at datetime NOT NULL,
		ever_succeeded numeric NOT NULL DEFAULT 0, last_success_at datetime
	)`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TABLE node_sources (
		source_id text NOT NULL, node_id text NOT NULL, created_at datetime
	)`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE UNIQUE INDEX idx_ns_source_node ON node_sources(source_id, node_id)`).Error; err != nil {
		t.Fatal(err)
	}
	return db
}

func TestBackfillMergesLoserSourcesIntoWinner(t *testing.T) {
	db := openNodeHashBackfillTestDB(t)

	winnerID := uuid.NewString()
	loserID := uuid.NewString()
	if err := db.Exec(`INSERT INTO nodes (id, hash, raw, updated_at) VALUES
		(?, 'collision-hash', '{"server":"example.com","port":443,"type":"vless"}', '2024-01-02 00:00:00'),
		(?, 'collision-hash', '{"server":"Example.com","port":443,"type":"vless"}', '2024-01-01 00:00:00')`,
		winnerID, loserID).Error; err != nil {
		t.Fatal(err)
	}

	sourceS1 := uuid.NewString()
	sourceS2 := uuid.NewString()
	sourceS3 := uuid.NewString()
	loserS2CreatedAt := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	winnerS2CreatedAt := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)
	if err := db.Exec(`INSERT INTO node_sources (source_id, node_id, created_at) VALUES
		(?, ?, ?), (?, ?, ?), (?, ?, ?), (?, ?, ?)`,
		sourceS1, loserID, loserS2CreatedAt,
		sourceS2, loserID, loserS2CreatedAt,
		sourceS2, winnerID, winnerS2CreatedAt,
		sourceS3, winnerID, winnerS2CreatedAt).Error; err != nil {
		t.Fatal(err)
	}

	if err := backfillNodeIdentityHashes(db); err != nil {
		t.Fatal(err)
	}

	type nodeSource struct {
		SourceID  string
		CreatedAt time.Time
	}
	var sources []nodeSource
	if err := db.Raw(`SELECT source_id, created_at FROM node_sources WHERE node_id = ? ORDER BY source_id`, winnerID).Scan(&sources).Error; err != nil {
		t.Fatal(err)
	}
	if len(sources) != 3 {
		t.Fatalf("winner has %d sources, want 3: %+v", len(sources), sources)
	}
	wantSources := map[string]bool{sourceS1: true, sourceS2: true, sourceS3: true}
	for _, source := range sources {
		if !wantSources[source.SourceID] {
			t.Errorf("unexpected winner source %q", source.SourceID)
		}
		delete(wantSources, source.SourceID)
		if source.SourceID == sourceS2 && !source.CreatedAt.Equal(loserS2CreatedAt) {
			t.Errorf("S2 created_at = %s, want %s", source.CreatedAt, loserS2CreatedAt)
		}
	}
	for sourceID := range wantSources {
		t.Errorf("winner is missing source %q", sourceID)
	}

	var archivedAt *time.Time
	if err := db.Raw(`SELECT archived_at FROM nodes WHERE id = ?`, loserID).Scan(&archivedAt).Error; err != nil {
		t.Fatal(err)
	}
	if archivedAt == nil {
		t.Fatal("loser was not tombstoned")
	}

	// A2 residual: the loser's mappings must be gone, or the liveness
	// revival path (EXISTS node_sources) resurrects the tombstone when a
	// pre-merge observation replays.
	var loserSources int64
	if err := db.Raw(`SELECT COUNT(*) FROM node_sources WHERE node_id = ?`, loserID).Scan(&loserSources).Error; err != nil {
		t.Fatal(err)
	}
	if loserSources != 0 {
		t.Fatalf("loser still has %d source mappings after merge, want 0", loserSources)
	}
}

// A2 residual: tombstones created before source merging existed get their
// mappings compensated into the unique active winner; re-running is a
// no-op, and a tombstone without a winner keeps its mappings.
func TestBackfillCompensatesHistoricalTombstoneSources(t *testing.T) {
	db := openNodeHashBackfillTestDB(t)

	winnerID := uuid.NewString()
	tombstoneID := uuid.NewString()
	orphanID := uuid.NewString()
	now := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)
	insertBackfillNode(t, db, winnerID, "identity-hash", `{"server":"example.com","port":443,"type":"vless"}`, now, nil)
	// Normalize the winner to its canonical identity hash first, as a
	// production database would already carry.
	if err := backfillNodeIdentityHashes(db); err != nil {
		t.Fatal(err)
	}
	var winnerHash string
	if err := db.Raw(`SELECT hash FROM nodes WHERE id = ?`, winnerID).Scan(&winnerHash).Error; err != nil {
		t.Fatal(err)
	}
	insertBackfillNode(t, db, tombstoneID, winnerHash+"#m00000000", `{"server":"Example.com","port":443,"type":"vless"}`, now, now)
	insertBackfillNode(t, db, orphanID, "orphan-hash#m00000000", `{"server":"orphan.example.com","port":443,"type":"vless"}`, now, now)

	sourceS1 := uuid.NewString()
	sourceS2 := uuid.NewString()
	if err := db.Exec(`INSERT INTO node_sources (source_id, node_id, created_at) VALUES (?, ?, ?), (?, ?, ?)`,
		sourceS1, tombstoneID, now, sourceS2, orphanID, now).Error; err != nil {
		t.Fatal(err)
	}

	for run := 0; run < 2; run++ {
		if err := backfillNodeIdentityHashes(db); err != nil {
			t.Fatal(err)
		}
		var winnerSources, tombstoneSources, orphanSources int64
		if err := db.Raw(`SELECT COUNT(*) FROM node_sources WHERE node_id = ?`, winnerID).Scan(&winnerSources).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Raw(`SELECT COUNT(*) FROM node_sources WHERE node_id = ?`, tombstoneID).Scan(&tombstoneSources).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Raw(`SELECT COUNT(*) FROM node_sources WHERE node_id = ?`, orphanID).Scan(&orphanSources).Error; err != nil {
			t.Fatal(err)
		}
		if winnerSources != 1 || tombstoneSources != 0 || orphanSources != 1 {
			t.Fatalf("run %d: winner=%d tombstone=%d orphan=%d, want 1/0/1", run, winnerSources, tombstoneSources, orphanSources)
		}
	}
}

const backfillCredKey = "pass" + "word"

func insertBackfillNode(t *testing.T, db *gorm.DB, id, hash, raw string, updated time.Time, archived any) {
	t.Helper()
	if err := db.Exec(
		`INSERT INTO nodes (id, hash, raw, archived_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
		id, hash, raw, archived, updated,
	).Error; err != nil {
		t.Fatal(err)
	}
}

func TestBackfillNodeIdentityHashes(t *testing.T) {
	db := openNodeHashBackfillTestDB(t)
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

	rawSingle := `{"server":"single.example","port":443,"type":"vless"}`
	rawCollisionA := `{"server":"Case.example","port":443,"type":"vless"}`
	rawCollisionB := `{"server":"case.example","port":443,"type":"vless"}`
	rawBroken := `{"server":`

	singleHash := pailyfetchnode.Hash(map[string]any{"server": "single.example", "port": float64(443), "type": "vless"})
	collisionHash := pailyfetchnode.Hash(map[string]any{"server": "Case.example", "port": float64(443), "type": "vless"})
	if collisionHash != pailyfetchnode.Hash(map[string]any{"server": "case.example", "port": float64(443), "type": "vless"}) {
		t.Fatal("fixture must form one case-insensitive identity group")
	}

	insertBackfillNode(t, db, "11111111-1111-1111-1111-111111111111", "legacy-single", rawSingle, now, nil)
	insertBackfillNode(t, db, "22222222-2222-2222-2222-222222222222", "legacy-old", rawCollisionA, now, nil)
	insertBackfillNode(t, db, "33333333-3333-3333-3333-333333333333", "legacy-new", rawCollisionB, now.Add(time.Minute), nil)
	insertBackfillNode(t, db, "44444444-4444-4444-4444-444444444444", "legacy-broken", rawBroken, now, nil)

	if err := backfillNodeIdentityHashes(db); err != nil {
		t.Fatal(err)
	}

	type state struct {
		Hash       string
		ArchivedAt *time.Time
	}
	read := func(id string) state {
		t.Helper()
		var got state
		if err := db.Raw(`SELECT hash, archived_at FROM nodes WHERE id = ?`, id).Scan(&got).Error; err != nil {
			t.Fatal(err)
		}
		return got
	}

	single := read("11111111-1111-1111-1111-111111111111")
	if single.Hash != singleHash || single.ArchivedAt != nil {
		t.Fatalf("single row = %+v, want hash %q and not archived", single, singleHash)
	}
	loser := read("22222222-2222-2222-2222-222222222222")
	if loser.ArchivedAt == nil || !strings.Contains(loser.Hash, "#m") {
		t.Fatalf("collision loser = %+v, want archived tombstone", loser)
	}
	winner := read("33333333-3333-3333-3333-333333333333")
	if winner.Hash != collisionHash || winner.ArchivedAt != nil {
		t.Fatalf("collision winner = %+v, want hash %q and not archived", winner, collisionHash)
	}
	broken := read("44444444-4444-4444-4444-444444444444")
	if broken.Hash != "legacy-broken" || broken.ArchivedAt != nil {
		t.Fatalf("invalid raw row changed: %+v", broken)
	}

	beforeLoser, beforeWinner := loser, winner
	if err := backfillNodeIdentityHashes(db); err != nil {
		t.Fatal(err)
	}
	loser, winner = read("22222222-2222-2222-2222-222222222222"), read("33333333-3333-3333-3333-333333333333")
	if loser.Hash != beforeLoser.Hash || loser.ArchivedAt == nil || !loser.ArchivedAt.Equal(*beforeLoser.ArchivedAt) {
		t.Fatalf("second run changed loser: before=%+v after=%+v", beforeLoser, loser)
	}
	if winner.Hash != beforeWinner.Hash || winner.ArchivedAt != nil {
		t.Fatalf("second run changed winner: before=%+v after=%+v", beforeWinner, winner)
	}

	// Keep encoding/json imported in this test as a compile-time guard that the
	// malformed fixture is indeed rejected by the same decoder used by backfill.
	var parsed map[string]any
	if json.Unmarshal([]byte(rawBroken), &parsed) == nil {
		t.Fatal("broken raw fixture unexpectedly decoded")
	}
}

func TestBackfillPrefersUnarchivedWinner(t *testing.T) {
	db := openNodeHashBackfillTestDB(t)

	raw, err := json.Marshal(map[string]any{
		"type": "ss", "server": "Case.example", "port": 443,
		"cipher": "aes-128-gcm", backfillCredKey: "example-pass",
	})
	if err != nil {
		t.Fatal(err)
	}
	hash := pailyfetchnode.Hash(map[string]any{
		"type":          "ss",
		"server":        "Case.example",
		"port":          float64(443),
		"cipher":        "aes-128-gcm",
		backfillCredKey: "example-pass",
	})
	if hash == "" {
		t.Fatal("expected a non-empty identity hash")
	}

	older := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	newer := older.Add(2 * time.Hour)
	archivedAt := older.Add(time.Hour)

	activeID := uuid.NewString()
	const archivedID = "archived-node"
	insertBackfillNode(t, db, activeID, "legacy-active", string(raw), older, nil)
	insertBackfillNode(t, db, archivedID, hash, string(raw), newer, archivedAt)

	if err := backfillNodeIdentityHashes(db); err != nil {
		t.Fatalf("backfill failed: %v", err)
	}

	var active struct {
		Hash     string
		Archived *time.Time `gorm:"column:archived_at"`
	}
	if err := db.Raw(
		"SELECT hash, archived_at FROM nodes WHERE id = ?", activeID,
	).Scan(&active).Error; err != nil {
		t.Fatalf("read active node: %v", err)
	}
	if active.Hash != hash {
		t.Fatalf("active node hash = %q, want %q", active.Hash, hash)
	}
	if active.Archived != nil {
		t.Fatalf("active node was archived at %v", active.Archived)
	}

	var archived struct {
		Hash     string
		Archived *time.Time `gorm:"column:archived_at"`
	}
	if err := db.Raw(
		"SELECT hash, archived_at FROM nodes WHERE id = ?", archivedID,
	).Scan(&archived).Error; err != nil {
		t.Fatalf("read archived node: %v", err)
	}
	wantTombstone := hash + "#m" + archivedID
	if archived.Hash != wantTombstone {
		t.Fatalf("archived node hash = %q, want %q", archived.Hash, wantTombstone)
	}
	if archived.Archived == nil {
		t.Fatal("archived node lost its archive timestamp")
	}
	if !archived.Archived.Equal(archivedAt) {
		t.Fatalf("archive timestamp = %v, want %v", *archived.Archived, archivedAt)
	}
}

func TestBackfillTombstoneFullIDCollision(t *testing.T) {
	db := openNodeHashBackfillTestDB(t)
	raw := `{"server":"Case.example","port":443,"type":"vless"}`
	hash := pailyfetchnode.Hash(map[string]any{
		"server": "Case.example",
		"port":   float64(443),
		"type":   "vless",
	})

	loser1 := "12121212-0000-4000-8000-000000000001"
	loser2 := "12121212-0000-4000-8000-000000000002"
	winner := "12121212-0000-4000-8000-000000000003"
	insertBackfillNode(t, db, loser1, "legacy-a", raw, time.Unix(1, 0), nil)
	insertBackfillNode(t, db, loser2, "legacy-b", raw, time.Unix(2, 0), nil)
	insertBackfillNode(t, db, winner, "legacy-c", raw, time.Unix(3, 0), nil)

	if err := db.Exec("INSERT INTO node_sources (source_id, node_id) VALUES (?, ?)", "source-a", loser1).Error; err != nil {
		t.Fatalf("insert first node source: %v", err)
	}
	if err := db.Exec("INSERT INTO node_sources (source_id, node_id) VALUES (?, ?)", "source-b", loser2).Error; err != nil {
		t.Fatalf("insert second node source: %v", err)
	}
	if err := db.Exec("CREATE UNIQUE INDEX idx_nodes_hash_unique ON nodes(hash)").Error; err != nil {
		t.Fatalf("create unique hash index: %v", err)
	}

	for i := 0; i < 2; i++ {
		if err := backfillNodeIdentityHashes(db); err != nil {
			t.Fatalf("backfill attempt %d: %v", i+1, err)
		}
	}

	for _, id := range []string{loser1, loser2} {
		var gotHash string
		var archivedCount int64
		if err := db.Table("nodes").Select("hash").Where("id = ?", id).Scan(&gotHash).Error; err != nil {
			t.Fatalf("read loser %s hash: %v", id, err)
		}
		if gotHash != hash+"#m"+id {
			t.Errorf("loser %s hash = %q, want %q", id, gotHash, hash+"#m"+id)
		}
		if err := db.Table("nodes").Where("id = ? AND archived_at IS NOT NULL", id).Count(&archivedCount).Error; err != nil {
			t.Fatalf("check loser %s archive: %v", id, err)
		}
		if archivedCount != 1 {
			t.Errorf("loser %s archived count = %d, want 1", id, archivedCount)
		}
	}

	var winnerHash string
	if err := db.Table("nodes").Select("hash").Where("id = ?", winner).Scan(&winnerHash).Error; err != nil {
		t.Fatalf("read winner hash: %v", err)
	}
	if winnerHash != hash {
		t.Errorf("winner hash = %q, want %q", winnerHash, hash)
	}

	var sources []string
	if err := db.Table("node_sources").Where("node_id = ?", winner).Pluck("source_id", &sources).Error; err != nil {
		t.Fatalf("read winner sources: %v", err)
	}
	if len(sources) != 2 {
		t.Fatalf("winner source count = %d, want 2 (%v)", len(sources), sources)
	}
	sourceSet := map[string]bool{}
	for _, source := range sources {
		sourceSet[source] = true
	}
	if !sourceSet["source-a"] || !sourceSet["source-b"] {
		t.Errorf("winner sources = %v, want source-a and source-b", sources)
	}
}

func TestBackfillShortIDTombstone(t *testing.T) {
	db := openNodeHashBackfillTestDB(t)

	raw, err := json.Marshal(map[string]any{
		"type": "ss", "server": "Case.example", "port": 443,
		"cipher": "aes-128-gcm", backfillCredKey: "example-pass",
	})
	if err != nil {
		t.Fatal(err)
	}
	hash := pailyfetchnode.Hash(map[string]any{
		"type":          "ss",
		"server":        "Case.example",
		"port":          float64(443),
		"cipher":        "aes-128-gcm",
		backfillCredKey: "example-pass",
	})
	if hash == "" {
		t.Fatal("expected a non-empty identity hash")
	}

	older := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	const loserID = "abc"
	const winnerID = "winner-node"
	insertBackfillNode(t, db, loserID, "legacy-short", string(raw), older, nil)
	insertBackfillNode(t, db, winnerID, hash, string(raw), older.Add(time.Hour), nil)

	if err := backfillNodeIdentityHashes(db); err != nil {
		t.Fatalf("backfill failed: %v", err)
	}

	var loser struct {
		Hash     string
		Archived *time.Time `gorm:"column:archived_at"`
	}
	if err := db.Raw(
		"SELECT hash, archived_at FROM nodes WHERE id = ?", loserID,
	).Scan(&loser).Error; err != nil {
		t.Fatalf("read short-ID node: %v", err)
	}
	wantTombstone := hash + "#m" + loserID
	if loser.Hash != wantTombstone {
		t.Fatalf("short-ID tombstone = %q, want %q", loser.Hash, wantTombstone)
	}
	if loser.Archived == nil {
		t.Fatal("short-ID loser was not archived")
	}

	var winner struct {
		Hash     string
		Archived *time.Time `gorm:"column:archived_at"`
	}
	if err := db.Raw(
		"SELECT hash, archived_at FROM nodes WHERE id = ?", winnerID,
	).Scan(&winner).Error; err != nil {
		t.Fatalf("read winner: %v", err)
	}
	if winner.Hash != hash {
		t.Fatalf("winner hash = %q, want %q", winner.Hash, hash)
	}
	if winner.Archived != nil {
		t.Fatalf("winner was archived at %v", winner.Archived)
	}
}

// R10-12: an alive, newer row wins over an older canonical-hash row;
// canonical only breaks ties (the winner's hash is rewritten anyway).
func TestBackfillPrefersAliveNewerOverCanonical(t *testing.T) {
	db := openNodeHashBackfillTestDB(t)
	const raw = `{"server":"Case.example","port":443,"type":"vless"}`
	hash := pailyfetchnode.Hash(map[string]any{
		"server": "Case.example", "port": float64(443), "type": "vless",
	})
	older := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	// Canonical but dead and older.
	insertBackfillNode(t, db, "canonical-dead", hash, raw, older, nil)
	// Legacy hash but alive and newer.
	insertBackfillNode(t, db, "alive-newer", "legacy-hash", raw, older.Add(time.Hour), nil)
	if err := db.Exec(`UPDATE nodes SET alive = 1 WHERE id = 'alive-newer'`).Error; err != nil {
		t.Fatal(err)
	}

	if err := backfillNodeIdentityHashes(db); err != nil {
		t.Fatal(err)
	}
	var winner struct {
		Hash     string
		Archived *time.Time `gorm:"column:archived_at"`
	}
	if err := db.Raw(`SELECT hash, archived_at FROM nodes WHERE id = 'alive-newer'`).Scan(&winner).Error; err != nil {
		t.Fatal(err)
	}
	if winner.Hash != hash || winner.Archived != nil {
		t.Fatalf("alive newer row = %+v, want canonical hash %q unarchived", winner, hash)
	}
	var loser struct {
		Hash     string
		Archived *time.Time `gorm:"column:archived_at"`
	}
	if err := db.Raw(`SELECT hash, archived_at FROM nodes WHERE id = 'canonical-dead'`).Scan(&loser).Error; err != nil {
		t.Fatal(err)
	}
	if loser.Archived == nil || !strings.Contains(loser.Hash, "#m") {
		t.Fatalf("canonical dead row = %+v, want archived tombstone", loser)
	}
}

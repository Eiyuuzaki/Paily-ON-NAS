package db

import (
	"testing"
	"time"

	pailyfetchnode "github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
)

// R16/C-01: tombstone raw identity takes precedence over its base hash.
func TestBackfillTombstoneRawIdentityDoesNotUseWrongBaseWinner(t *testing.T) {
	db := openNodeHashBackfillTestDB(t)
	now := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	rawA := `{"server":"winner.example","port":443,"type":"vless"}`
	rawB := `{"server":"other.example","port":443,"type":"vless"}`
	hashA := pailyfetchnode.Hash(map[string]any{
		"server": "winner.example", "port": float64(443), "type": "vless",
	})
	hashB := pailyfetchnode.Hash(map[string]any{
		"server": "other.example", "port": float64(443), "type": "vless",
	})
	if hashA == hashB {
		t.Fatal("test identities unexpectedly have the same canonical hash")
	}
	winnerID := "00000000-0000-0000-0000-000000000051"
	tombstoneID := "00000000-0000-0000-0000-000000000052"
	insertBackfillNode(t, db, winnerID, hashA, rawA, now, nil)
	insertBackfillNode(t, db, tombstoneID, hashA+"#m00000000", rawB, now, now)
	sourceID := "10000000-0000-0000-0000-000000000051"
	if err := db.Exec(
		`INSERT INTO node_sources (source_id, node_id, created_at) VALUES (?, ?, ?)`,
		sourceID, tombstoneID, now,
	).Error; err != nil {
		t.Fatal(err)
	}
	if err := backfillNodeIdentityHashes(db); err != nil {
		t.Fatal(err)
	}
	var winnerSources, tombstoneSources int64
	if err := db.Raw(`SELECT COUNT(*) FROM node_sources WHERE node_id = ?`, winnerID).Scan(&winnerSources).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Raw(`SELECT COUNT(*) FROM node_sources WHERE node_id = ?`, tombstoneID).Scan(&tombstoneSources).Error; err != nil {
		t.Fatal(err)
	}
	if winnerSources != 0 || tombstoneSources != 1 {
		t.Fatalf("winner=%d tombstone=%d, want 0/1", winnerSources, tombstoneSources)
	}
}

// R16/C-02: a changed hash revision clears admissions even without a rename.
func TestBackfillRevisionClearsPendingAdmissionsOnce(t *testing.T) {
	db := openNodeHashBackfillTestDB(t)
	if err := db.Exec(`CREATE TABLE fetch_inbox (
		id text PRIMARY KEY, admission_json text, processed_at datetime
	)`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TABLE configs (
		key text PRIMARY KEY, value text NOT NULL, description text, updated_at datetime
	)`).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	raw := `{"server":"stable.example","port":443,"type":"vless"}`
	canonical := pailyfetchnode.Hash(map[string]any{
		"server": "stable.example", "port": float64(443), "type": "vless",
	})
	insertBackfillNode(t, db, "00000000-0000-0000-0000-000000000061", canonical, raw, now, nil)
	if err := db.Exec(
		`INSERT INTO fetch_inbox (id, admission_json) VALUES (?, ?)`,
		"first", `{"decision":"allow"}`,
	).Error; err != nil {
		t.Fatal(err)
	}
	if err := backfillNodeIdentityHashes(db); err != nil {
		t.Fatal(err)
	}
	var admission *string
	if err := db.Raw(`SELECT admission_json FROM fetch_inbox WHERE id = 'first'`).Scan(&admission).Error; err != nil {
		t.Fatal(err)
	}
	if admission != nil {
		t.Fatalf("first admission=%q, want cleared", *admission)
	}
	var revision string
	if err := db.Raw(
		`SELECT value FROM configs WHERE key = ?`,
		nodeIdentityHashRevisionConfigKey,
	).Scan(&revision).Error; err != nil {
		t.Fatal(err)
	}
	if revision != nodeIdentityHashRevision {
		t.Fatalf("stored revision=%q, want %q", revision, nodeIdentityHashRevision)
	}

	if err := db.Exec(
		`INSERT INTO fetch_inbox (id, admission_json) VALUES (?, ?)`,
		"second", `{"decision":"allow"}`,
	).Error; err != nil {
		t.Fatal(err)
	}
	if err := backfillNodeIdentityHashes(db); err != nil {
		t.Fatal(err)
	}
	admission = nil
	if err := db.Raw(`SELECT admission_json FROM fetch_inbox WHERE id = 'second'`).Scan(&admission).Error; err != nil {
		t.Fatal(err)
	}
	if admission == nil || *admission == "" {
		t.Fatal("second admission was cleared despite the current revision and no rename")
	}
}

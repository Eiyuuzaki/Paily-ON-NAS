package db

import (
	"testing"
	"time"

	pailyfetchnode "github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
)

// R15/C-02: tombstone raw recovers a canonical winner hash after an earlier rename.
func TestBackfillCompensatesTombstoneUsingRawHash(t *testing.T) {
	db := openNodeHashBackfillTestDB(t)
	now := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	winnerID := "00000000-0000-0000-0000-000000000031"
	tombstoneID := "00000000-0000-0000-0000-000000000032"
	raw := `{"server":"example.com","port":443,"type":"vless","uuid":"u1","tls":false}`
	canonical := pailyfetchnode.Hash(map[string]any{
		"server": "example.com", "port": float64(443), "type": "vless", "uuid": "u1", "tls": false,
	})
	insertBackfillNode(t, db, winnerID, canonical, raw, now, nil)
	insertBackfillNode(t, db, tombstoneID, "old-base-hash#m00000000", raw, now, now)
	sourceID := "10000000-0000-0000-0000-000000000031"
	if err := db.Exec(`INSERT INTO node_sources (source_id, node_id, created_at) VALUES (?, ?, ?)`,
		sourceID, tombstoneID, now).Error; err != nil {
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
	if winnerSources != 1 || tombstoneSources != 0 {
		t.Fatalf("winner=%d tombstone=%d, want 1/0", winnerSources, tombstoneSources)
	}
}

// R15/C-08: a hash rename invalidates pending admission decisions only.
func TestBackfillClearsPendingAdmissionsOnlyAfterRename(t *testing.T) {
	db := openNodeHashBackfillTestDB(t)
	if err := db.Exec(`CREATE TABLE fetch_inbox (
		id text PRIMARY KEY, admission_json text, processed_at datetime
	)`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO fetch_inbox (id, admission_json, processed_at) VALUES
		('pending', '{"decision":"allow"}', NULL),
		('processed', '{"decision":"allow"}', CURRENT_TIMESTAMP)`).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	raw := `{"server":"rename.example","port":443,"type":"vless"}`
	insertBackfillNode(t, db, "00000000-0000-0000-0000-000000000041", "legacy-hash", raw, now, nil)
	if err := backfillNodeIdentityHashes(db); err != nil {
		t.Fatal(err)
	}
	var pending, processed *string
	if err := db.Raw(`SELECT admission_json FROM fetch_inbox WHERE id = 'pending'`).Scan(&pending).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Raw(`SELECT admission_json FROM fetch_inbox WHERE id = 'processed'`).Scan(&processed).Error; err != nil {
		t.Fatal(err)
	}
	if pending != nil || processed == nil || *processed == "" {
		t.Fatalf("pending admission=%v processed admission=%v, want cleared/untouched", pending, processed)
	}

	noRenameDB := openNodeHashBackfillTestDB(t)
	if err := noRenameDB.Exec(`CREATE TABLE fetch_inbox (
		id text PRIMARY KEY, admission_json text, processed_at datetime
	)`).Error; err != nil {
		t.Fatal(err)
	}
	if err := noRenameDB.Exec(`INSERT INTO fetch_inbox (id, admission_json) VALUES ('pending', '{"decision":"allow"}')`).Error; err != nil {
		t.Fatal(err)
	}
	canonical := pailyfetchnode.Hash(map[string]any{"server": "stable.example", "port": float64(443), "type": "vless"})
	insertBackfillNode(t, noRenameDB, "00000000-0000-0000-0000-000000000042", canonical,
		`{"server":"stable.example","port":443,"type":"vless"}`, now, nil)
	if err := backfillNodeIdentityHashes(noRenameDB); err != nil {
		t.Fatal(err)
	}
	var admission string
	if err := noRenameDB.Raw(`SELECT admission_json FROM fetch_inbox WHERE id = 'pending'`).Scan(&admission).Error; err != nil {
		t.Fatal(err)
	}
	if admission == "" {
		t.Fatal("no-rename run cleared pending admission")
	}
}

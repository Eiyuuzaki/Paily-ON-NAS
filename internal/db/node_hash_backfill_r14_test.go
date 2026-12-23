package db

import (
	"testing"
	"time"

	pailyfetchnode "github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
)

// R14/C-08: a historical tombstone whose base is the winner's OLD hash
// must still be compensated after the winner is rewritten to the new
// canonical hash in the same backfill run.
func TestBackfillCompensatesTombstoneAfterWinnerRename(t *testing.T) {
	db := openNodeHashBackfillTestDB(t)
	now := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)

	winnerID := "00000000-0000-0000-0000-000000000021"
	tombstoneID := "00000000-0000-0000-0000-000000000022"
	raw := `{"server":"example.com","port":443,"type":"vless","uuid":"u1","tls":false}`
	insertBackfillNode(t, db, winnerID, "old-base-hash", raw, now, nil)
	insertBackfillNode(t, db, tombstoneID, "old-base-hash#m00000000", raw, now, now)

	sourceID := "10000000-0000-0000-0000-000000000021"
	if err := db.Exec(`INSERT INTO node_sources (source_id, node_id, created_at) VALUES (?, ?, ?)`,
		sourceID, tombstoneID, now).Error; err != nil {
		t.Fatal(err)
	}

	if err := backfillNodeIdentityHashes(db); err != nil {
		t.Fatal(err)
	}

	wantHash := pailyfetchnode.Hash(map[string]any{
		"server": "example.com", "port": float64(443), "type": "vless", "uuid": "u1", "tls": false,
	})
	var winnerHash string
	if err := db.Raw(`SELECT hash FROM nodes WHERE id = ?`, winnerID).Scan(&winnerHash).Error; err != nil {
		t.Fatal(err)
	}
	if winnerHash != wantHash {
		t.Fatalf("winner hash = %q, want canonical %q", winnerHash, wantHash)
	}
	var winnerSources, tombstoneSources int64
	if err := db.Raw(`SELECT COUNT(*) FROM node_sources WHERE node_id = ?`, winnerID).Scan(&winnerSources).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Raw(`SELECT COUNT(*) FROM node_sources WHERE node_id = ?`, tombstoneID).Scan(&tombstoneSources).Error; err != nil {
		t.Fatal(err)
	}
	if winnerSources != 1 || tombstoneSources != 0 {
		t.Fatalf("winner=%d tombstone=%d, want 1/0 (compensation after rename)", winnerSources, tombstoneSources)
	}
}

package db

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestBackfillMergesSuccessEvidenceIntoWinner(t *testing.T) {
	t.Run("winner hash already canonical still updates evidence", func(t *testing.T) {
		db := openNodeHashBackfillTestDB(t)
		base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		winnerID, loserID := uuid.NewString(), uuid.NewString()
		sOld := base.Add(24 * time.Hour)
		sNew := base.Add(72 * time.Hour)
		raw := `{"server":"Case.example","port":443,"type":"vless"}`
		insertBackfillNode(t, db, winnerID, "placeholder", raw, base.Add(10*time.Hour), nil)
		// Normalize winner first so its stored hash is already canonical.
		if err := backfillNodeIdentityHashes(db); err != nil {
			t.Fatal(err)
		}
		var canonical string
		if err := db.Raw(`SELECT hash FROM nodes WHERE id = ?`, winnerID).Scan(&canonical).Error; err != nil {
			t.Fatal(err)
		}
		insertBackfillNode(t, db, loserID, canonical, raw, base, nil)
		if err := db.Exec(`UPDATE nodes SET ever_succeeded = 0, last_success_at = ? WHERE id = ?`, sOld, winnerID).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Exec(`UPDATE nodes SET ever_succeeded = 1, last_success_at = ? WHERE id = ?`, sNew, loserID).Error; err != nil {
			t.Fatal(err)
		}
		if err := backfillNodeIdentityHashes(db); err != nil {
			t.Fatal(err)
		}
		var got struct {
			Hash          string
			EverSucceeded bool
			LastSuccessAt *time.Time
		}
		if err := db.Raw(`SELECT hash, ever_succeeded, last_success_at FROM nodes WHERE id = ?`, winnerID).Scan(&got).Error; err != nil {
			t.Fatal(err)
		}
		if got.Hash != canonical || !got.EverSucceeded || got.LastSuccessAt == nil || !got.LastSuccessAt.Equal(sNew) {
			t.Fatalf("winner evidence not merged without hash rename: %+v", got)
		}
		var loserArchived bool
		if err := db.Raw(`SELECT archived_at IS NOT NULL FROM nodes WHERE id = ?`, loserID).Scan(&loserArchived).Error; err != nil {
			t.Fatal(err)
		}
		if !loserArchived {
			t.Fatal("loser was not archived")
		}
	})

	t.Run("dead unarchived winner merges max last success and OR ever succeeded", func(t *testing.T) {
		db := openNodeHashBackfillTestDB(t)
		base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		winnerID, loser1ID, loser2ID := uuid.NewString(), uuid.NewString(), uuid.NewString()
		raw := `{"server":"merge-evidence.example","port":443,"type":"vless"}`
		s1 := base.Add(10 * time.Hour)
		s2 := base.Add(50 * time.Hour)
		insertBackfillNode(t, db, winnerID, "legacy-winner-hash", raw, base.Add(20*time.Hour), nil)
		insertBackfillNode(t, db, loser1ID, "legacy-loser-hash", raw, base, nil)
		insertBackfillNode(t, db, loser2ID, "legacy-loser2-hash", raw, base.Add(time.Minute), nil)
		if err := db.Exec(`UPDATE nodes SET ever_succeeded = 0, last_success_at = NULL WHERE id = ?`, winnerID).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Exec(`UPDATE nodes SET ever_succeeded = 1, last_success_at = ? WHERE id = ?`, s1, loser1ID).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Exec(`UPDATE nodes SET ever_succeeded = 0, last_success_at = ? WHERE id = ?`, s2, loser2ID).Error; err != nil {
			t.Fatal(err)
		}
		if err := backfillNodeIdentityHashes(db); err != nil {
			t.Fatal(err)
		}
		var got struct {
			EverSucceeded bool
			LastSuccessAt *time.Time
			ArchivedAt    *time.Time
		}
		if err := db.Raw(`SELECT ever_succeeded, last_success_at, archived_at FROM nodes WHERE id = ?`, winnerID).Scan(&got).Error; err != nil {
			t.Fatal(err)
		}
		if !got.EverSucceeded || got.LastSuccessAt == nil || !got.LastSuccessAt.Equal(s2) || got.ArchivedAt != nil {
			t.Fatalf("merged winner = %+v, want ever=true last=%v unarchived", got, s2)
		}
		var archivedLosers int64
		if err := db.Raw(`SELECT COUNT(*) FROM nodes WHERE id IN (?, ?) AND archived_at IS NOT NULL AND hash LIKE '%#m%'`, loser1ID, loser2ID).Scan(&archivedLosers).Error; err != nil {
			t.Fatal(err)
		}
		if archivedLosers != 2 {
			t.Fatalf("archived tombstone losers = %d, want 2", archivedLosers)
		}
	})
}

type backfillSQLTrace struct {
	winnerSelects int
	sourceInserts int
	sourceDeletes int
}

func (c *backfillSQLTrace) LogMode(logger.LogLevel) logger.Interface { return c }
func (c *backfillSQLTrace) Info(context.Context, string, ...any)     {}
func (c *backfillSQLTrace) Warn(context.Context, string, ...any)     {}
func (c *backfillSQLTrace) Error(context.Context, string, ...any)    {}
func (c *backfillSQLTrace) Trace(_ context.Context, _ time.Time, fc func() (string, int64), _ error) {
	sql, _ := fc()
	if strings.Contains(sql, "SELECT id FROM nodes WHERE hash =") {
		c.winnerSelects++
	}
	if strings.Contains(sql, "INSERT INTO node_sources") {
		c.sourceInserts++
	}
	if strings.Contains(sql, "DELETE FROM node_sources") {
		c.sourceDeletes++
	}
}

func TestBackfillSkipsTombstonesWithoutSourceLinks(t *testing.T) {
	db := openNodeHashBackfillTestDB(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	raw := `{"server":"tomb-skip.example","port":443,"type":"vless"}`
	tombID := uuid.NewString()
	insertBackfillNode(t, db, tombID, "somehash#mdeadbeef", raw, now, now)

	for run := 1; run <= 2; run++ {
		trace := &backfillSQLTrace{}
		if err := backfillNodeIdentityHashes(db.Session(&gorm.Session{Logger: trace})); err != nil {
			t.Fatal(err)
		}
		if trace.winnerSelects != 0 || trace.sourceInserts != 0 || trace.sourceDeletes != 0 {
			t.Fatalf("run %d: unlinked tombstone caused winner selects=%d inserts=%d deletes=%d",
				run, trace.winnerSelects, trace.sourceInserts, trace.sourceDeletes)
		}
	}

	// A tombstone that still owns source mappings is still compensated.
	winnerID := uuid.NewString()
	insertBackfillNode(t, db, winnerID, "winner-base", raw, now, nil)
	if err := db.Exec(`INSERT INTO node_sources (source_id, node_id, created_at) VALUES (?, ?, ?)`,
		uuid.NewString(), tombID, now).Error; err != nil {
		t.Fatal(err)
	}
	trace := &backfillSQLTrace{}
	if err := backfillNodeIdentityHashes(db.Session(&gorm.Session{Logger: trace})); err != nil {
		t.Fatal(err)
	}
	if trace.sourceInserts == 0 || trace.sourceDeletes == 0 {
		t.Fatalf("linked tombstone was not compensated: %+v", trace)
	}
}

package cleanup

import (
	"context"
	"database/sql/driver"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func parseArchiveUUID(t *testing.T, s string) uuid.UUID {
	t.Helper()
	id, err := uuid.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// Three candidate pages where the first two UPDATEs affect 0 rows: the loop must
// still advance lastID from each page's last candidate ID and reach page 3, with
// aggregates scoped to the page IDs rather than full-table GROUP BY rescans.
func TestArchiveKeysetCursorAdvancesAcrossEmptyPages(t *testing.T) {
	makePage := func(prefix string, n int) ([]string, []dbtest.Row) {
		ids := make([]string, n)
		rows := make([]dbtest.Row, n)
		for i := 0; i < n; i++ {
			ids[i] = fmt.Sprintf("%s-%07d", prefix, i)
			rows[i] = dbtest.Row{ids[i]}
		}
		return ids, rows
	}
	ids1, rows1 := makePage("00000000-0000-0000-0000-1", deleteBatchSize)
	ids2, rows2 := makePage("00000000-0000-0000-0000-2", deleteBatchSize)
	_, rows3 := makePage("00000000-0000-0000-0000-3", 7)

	ctx := context.Background()
	runs := []struct {
		name string
		fn   func(*gorm.DB) (int64, error)
	}{
		{"archiveNeverAliveNodes", func(db *gorm.DB) (int64, error) {
			return archiveNeverAliveNodes(ctx, db, time.Now().AddDate(0, 0, -3))
		}},
		{"archiveNeverAliveByChecks", func(db *gorm.DB) (int64, error) {
			return archiveNeverAliveByChecks(ctx, db, 5)
		}},
		{"archiveExhaustedNodes", func(db *gorm.DB) (int64, error) {
			return archiveExhaustedNodes(ctx, db, time.Now().AddDate(0, 0, -3), 5)
		}},
		{"archiveStaleDeadNodes", func(db *gorm.DB) (int64, error) {
			return archiveStaleDeadNodes(ctx, db, time.Now().AddDate(0, 0, -3))
		}},
	}
	for _, run := range runs {
		t.Run(run.name, func(t *testing.T) {
			pageStep := func(rows []dbtest.Row, expectLast *string) dbtest.Step {
				s := dbtest.Step{
					SQL:     "SELECT n.id FROM nodes n WHERE n.alive = false AND n.archived_at IS NULL",
					Columns: "id",
					Rows:    rows,
					Check: func(q string) {
						if expectLast == nil {
							if strings.Contains(q, "n.id >") {
								t.Errorf("first page should not filter n.id >: %s", q)
							}
						} else if !strings.Contains(q, "n.id >") {
							t.Errorf("subsequent page missing keyset n.id >: %s", q)
						}
						if strings.Contains(q, "GROUP BY") {
							t.Errorf("page query must not run GROUP BY: %s", q)
						}
					},
				}
				if expectLast != nil {
					s.Args = []driver.Value{*expectLast, int64(deleteBatchSize)}
				}
				return s
			}
			updateStep := func(noMatch bool) dbtest.Step {
				return dbtest.Step{
					SQL:     "UPDATE nodes SET archived_at =",
					Write:   true,
					NoMatch: noMatch,
					Check: func(q string) {
						if !strings.Contains(q, "WHERE node_id IN (") || !strings.Contains(q, "n.id IN (") {
							t.Errorf("update not scoped to page IDs: %s", q)
						}
					},
				}
			}
			last1, last2 := ids1[len(ids1)-1], ids2[len(ids2)-1]
			// Each page update runs in a transaction that pre-locks the
			// page in id order (reaudit5 concurrency L4).
			lockSteps := func(noMatch bool) []dbtest.Step {
				return []dbtest.Step{
					{SQL: "BEGIN", Write: true},
					{SQL: "ORDER BY id FOR NO KEY UPDATE", Columns: "id"},
					updateStep(noMatch),
					{SQL: "COMMIT", Write: true},
				}
			}
			steps := []dbtest.Step{pageStep(rows1, nil)}
			steps = append(steps, lockSteps(true)...)
			steps = append(steps, pageStep(rows2, &last1))
			steps = append(steps, lockSteps(true)...)
			steps = append(steps, pageStep(rows3, &last2))
			steps = append(steps, lockSteps(false)...)
			db := dbtest.Open(t, steps...)
			rows, err := run.fn(db)
			if err != nil {
				t.Fatalf("archive returned error: %v", err)
			}
			// dbtest ExecContext reports 1 row per non-NoMatch write: only page 3.
			if rows != 1 {
				t.Fatalf("total archived = %d, want 1 (pages 1-2 reported 0 affected)", rows)
			}
		})
	}
}

// End-to-end SQLite run across >2 candidate pages with interleaved safety guards.
func TestArchiveNeverAliveByChecksMultiPageSQLite(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:archive-multipage?mode=memory&cache=shared"),
		&gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Node{}, &model.NodeInitialCheck{}); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	oldCreated := now.AddDate(0, 0, -30)
	const totalNodes = 2*deleteBatchSize + 25
	nodes := make([]model.Node, 0, totalNodes+2)
	checks := make([]model.NodeInitialCheck, 0, (totalNodes+2)*5)
	for i := 0; i < totalNodes; i++ {
		id := fmt.Sprintf("%08d-0000-0000-0000-000000000000", i+1)
		// Spread every 97th node outside the recent-probe guard: those nodes
		// must survive even though they are never-succeeded and in candidate pages.
		checkedAt := now.Add(-time.Hour)
		if i%97 == 0 {
			checkedAt = now.Add(-72 * time.Hour)
		}
		uid := parseArchiveUUID(t, id)
		nodes = append(nodes, model.Node{
			ID: uid, Hash: fmt.Sprintf("hash-%d", i), Server: "192.0.2.1",
			Protocol: "vless", Raw: "{}", Alive: false, EverSucceeded: false,
			CreatedAt: oldCreated, UpdatedAt: oldCreated,
		})
		for k := 0; k < 5; k++ {
			checks = append(checks, model.NodeInitialCheck{
				NodeID: uid, LatencyMs: -1, CheckedAt: checkedAt,
			})
		}
	}
	// Control: ever_succeeded=true with recent failures must never be archived.
	everID := uuid.New()
	nodes = append(nodes, model.Node{
		ID: everID, Hash: "hash-ever", Server: "192.0.2.2", Protocol: "vless", Raw: "{}",
		Alive: false, EverSucceeded: true, CreatedAt: oldCreated, UpdatedAt: oldCreated,
	})
	for k := 0; k < 5; k++ {
		checks = append(checks, model.NodeInitialCheck{NodeID: everID, LatencyMs: -1, CheckedAt: now.Add(-time.Hour)})
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.CreateInBatches(&nodes, 500).Error; err != nil {
			return err
		}
		return tx.CreateInBatches(&checks, 1000).Error
	}); err != nil {
		t.Fatal(err)
	}

	archived, err := archiveNeverAliveByChecks(context.Background(), db, 5)
	if err != nil {
		t.Fatal(err)
	}
	expectedArchived := int64(totalNodes - (totalNodes+96)/97)
	if archived != expectedArchived {
		t.Fatalf("archived = %d, want %d", archived, expectedArchived)
	}
	var everArchived int64
	if err := db.Model(&model.Node{}).Where("id = ? AND archived_at IS NOT NULL", everID).Count(&everArchived).Error; err != nil {
		t.Fatal(err)
	}
	if everArchived != 0 {
		t.Fatal("ever_succeeded control node was archived")
	}
	// Idempotent second run finds no unarchived eligible candidates.
	again, err := archiveNeverAliveByChecks(context.Background(), db, 5)
	if err != nil || again != 0 {
		t.Fatalf("second run = (%d, %v), want (0, nil)", again, err)
	}
}

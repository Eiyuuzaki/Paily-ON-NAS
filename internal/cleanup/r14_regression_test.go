package cleanup

import (
	"context"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// R14 D-01: archive rules must honor the persisted nodes.last_success_at
// after the latest success row has been retention-pruned. A dead node that
// later fails again must still be retired by the stale and exhausted rules.
func TestArchiveRulesUsePersistedLastSuccess(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:r14-archive-last-success?mode=memory&cache=shared"),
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
	cutoff := now.AddDate(0, 0, -7)
	const minChecks = 5

	seed := func(hash string, lastSuccess time.Time) uuid.UUID {
		id := uuid.New()
		ls := lastSuccess
		node := model.Node{
			ID: id, Hash: hash, Server: "192.0.2.1", Port: 443,
			Protocol: "vless", Raw: "{}", Alive: false,
			EverSucceeded: true, LastSuccessAt: &ls,
			CreatedAt: now.AddDate(0, 0, -30), UpdatedAt: now,
		}
		if err := db.Create(&node).Error; err != nil {
			t.Fatal(err)
		}
		for i := 0; i < minChecks; i++ {
			row := model.NodeInitialCheck{NodeID: id, LatencyMs: -1, CheckedAt: now.Add(-time.Duration(i) * time.Hour)}
			if err := db.Create(&row).Error; err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	archived := func(id uuid.UUID) bool {
		var node model.Node
		if err := db.First(&node, "id = ?", id).Error; err != nil {
			t.Fatal(err)
		}
		return node.ArchivedAt != nil
	}

	ctx := context.Background()
	staleOld := seed("stale-old", now.AddDate(0, 0, -9))
	control := seed("recent-control", now.AddDate(0, 0, -1))
	if _, err := archiveStaleDeadNodes(ctx, db, cutoff); err != nil {
		t.Fatal(err)
	}
	if !archived(staleOld) {
		t.Fatal("stale node with persisted last_success_at was not archived")
	}
	if archived(control) {
		t.Fatal("control with recent persisted last_success_at was archived by stale rule")
	}

	exhaustedOld := seed("exhausted-old", now.AddDate(0, 0, -9))
	if _, err := archiveExhaustedNodes(ctx, db, cutoff, minChecks); err != nil {
		t.Fatal(err)
	}
	if !archived(exhaustedOld) {
		t.Fatal("exhausted node with persisted last_success_at was not archived")
	}
	if archived(control) {
		t.Fatal("control with recent persisted last_success_at was archived by exhausted rule")
	}
}

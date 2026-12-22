package workerhealth

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// R10-9: replaying an older run after a newer one applied must not
// repeat its transition. Two all-failed (bad) runs take the breaker
// healthy -> degraded -> open; replaying run 1 must be a no-op.
func TestEvaluateRunStaleReplayIsNoOp(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "wh.sqlite")),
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
	if err := db.AutoMigrate(&model.Node{}, &model.NodeDeepCheck{}, &model.Source{},
		&model.NodeSource{}, &model.WorkerHealth{}, &model.WorkerHealthHistory{},
		&model.CheckerRun{}); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	src := model.Source{ID: uuid.New(), Type: "node", Content: "x", Origin: "self-built"}
	if err := db.Create(&src).Error; err != nil {
		t.Fatal(err)
	}
	nodeID := uuid.New()
	if err := db.Create(&model.Node{
		ID: nodeID, Hash: "h1", Server: "192.0.2.1", Protocol: "vless",
		Raw: fmt.Sprintf(`{"servername":%q}`, "relay.example.com"),
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeSource{NodeID: nodeID, SourceID: src.ID}).Error; err != nil {
		t.Fatal(err)
	}

	run1, run2 := uuid.New(), uuid.New()
	for i, run := range []uuid.UUID{run1, run2} {
		at := now.Add(time.Duration(i) * time.Hour)
		if err := db.Create(&model.CheckerRun{
			ID: run, CheckerTag: "default", NodeCount: 1, CompletedAt: at,
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.NodeDeepCheck{
			NodeID: nodeID, CheckRunID: run, AvgLatencyMs: -1,
			Source: "direct", CheckedAt: at,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}

	ctx := context.Background()
	for _, run := range []uuid.UUID{run1, run2} {
		if err := EvaluateRun(ctx, db, run.String()); err != nil {
			t.Fatal(err)
		}
	}
	var health model.WorkerHealth
	if err := db.First(&health).Error; err != nil {
		t.Fatal(err)
	}
	if health.State != string(Open) || health.LastEvaluatedRunID != run2.String() {
		t.Fatalf("after two bad runs: %+v, want open at run2", health)
	}
	var historyBefore int64
	if err := db.Model(&model.WorkerHealthHistory{}).Count(&historyBefore).Error; err != nil {
		t.Fatal(err)
	}

	if err := EvaluateRun(ctx, db, run1.String()); err != nil {
		t.Fatal(err)
	}
	if err := db.First(&health).Error; err != nil {
		t.Fatal(err)
	}
	var historyAfter int64
	if err := db.Model(&model.WorkerHealthHistory{}).Count(&historyAfter).Error; err != nil {
		t.Fatal(err)
	}
	if health.LastEvaluatedRunID != run2.String() || historyAfter != historyBefore {
		t.Fatalf("stale replay moved the breaker: last=%s history %d->%d",
			health.LastEvaluatedRunID, historyBefore, historyAfter)
	}
}

// Equal completion times follow the same UUID DESC tie-break as latest-run queries.
func TestEvaluateRunEqualTimeUUIDTieBreak(t *testing.T) {
	smaller := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	larger := uuid.MustParse("00000000-0000-0000-0000-000000000002")

	t.Run("larger first makes smaller replay stale", func(t *testing.T) {
		before, after, historyBefore, historyAfter := evaluateEqualTimeRuns(t, larger, smaller, smaller, larger)
		if after.State != before.State || after.ConsBad != before.ConsBad ||
			after.ConsGood != before.ConsGood || after.InconclusiveStreak != before.InconclusiveStreak ||
			after.LastEvaluatedRunID != larger.String() || historyAfter != historyBefore {
			t.Fatalf("stale equal-time replay changed breaker: before=%+v after=%+v history %d->%d",
				before, after, historyBefore, historyAfter)
		}
	})

	t.Run("larger UUID after smaller is evaluated", func(t *testing.T) {
		_, after, historyBefore, historyAfter := evaluateEqualTimeRuns(t, smaller, larger, smaller, larger)
		if after.State != string(Open) || after.LastEvaluatedRunID != larger.String() || historyAfter <= historyBefore {
			t.Fatalf("newer equal-time run not evaluated: health=%+v history %d->%d",
				after, historyBefore, historyAfter)
		}
	})
}

func evaluateEqualTimeRuns(t *testing.T, first, second, smaller, larger uuid.UUID) (model.WorkerHealth, model.WorkerHealth, int64, int64) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Node{}, &model.NodeDeepCheck{}, &model.Source{},
		&model.NodeSource{}, &model.WorkerHealth{}, &model.WorkerHealthHistory{},
		&model.CheckerRun{}); err != nil {
		t.Fatal(err)
	}

	at := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	src := model.Source{ID: uuid.New(), Type: "node", Content: "x", Origin: "self-built"}
	if err := db.Create(&src).Error; err != nil {
		t.Fatal(err)
	}
	nodeID := uuid.New()
	if err := db.Create(&model.Node{
		ID: nodeID, Hash: "h-equal-time", Server: "192.0.2.1", Protocol: "vless",
		Raw: fmt.Sprintf(`{"servername":%q}`, "relay.example.com"),
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeSource{NodeID: nodeID, SourceID: src.ID}).Error; err != nil {
		t.Fatal(err)
	}
	for _, id := range []uuid.UUID{smaller, larger} {
		if err := db.Create(&model.CheckerRun{
			ID: id, CheckerTag: "default", NodeCount: 1, CompletedAt: at,
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.NodeDeepCheck{
			NodeID: nodeID, CheckRunID: id, AvgLatencyMs: -1,
			Source: "direct", CheckedAt: at,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}

	ctx := context.Background()
	for _, id := range []uuid.UUID{first} {
		if err := EvaluateRun(ctx, db, id.String()); err != nil {
			t.Fatal(err)
		}
	}
	before := loadTestWorkerHealth(t, db)
	var historyBefore int64
	if err := db.Model(&model.WorkerHealthHistory{}).Count(&historyBefore).Error; err != nil {
		t.Fatal(err)
	}
	if err := EvaluateRun(ctx, db, second.String()); err != nil {
		t.Fatal(err)
	}
	after := loadTestWorkerHealth(t, db)
	var historyAfter int64
	if err := db.Model(&model.WorkerHealthHistory{}).Count(&historyAfter).Error; err != nil {
		t.Fatal(err)
	}
	return before, after, historyBefore, historyAfter
}

func loadTestWorkerHealth(t *testing.T, db *gorm.DB) model.WorkerHealth {
	t.Helper()
	var health model.WorkerHealth
	if err := db.First(&health).Error; err != nil {
		t.Fatal(err)
	}
	return health
}

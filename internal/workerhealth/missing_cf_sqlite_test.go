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

func openWorkerHealthTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "wh.sqlite")),
		&gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Node{}, &model.NodeDeepCheck{}, &model.Source{},
		&model.NodeSource{}, &model.WorkerHealth{}, &model.WorkerHealthHistory{},
		&model.CheckerRun{}); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestEvaluateRunAdvancesNonHealthyWorkersMissingCFDetail(t *testing.T) {
	db := openWorkerHealthTestDB(t)
	now := time.Now().UTC()
	recentSince := now.Add(-time.Hour)
	ttlSince := now.Add(-InconclusiveDecayTTL - time.Hour)
	seedHealth := func(id string, state State, streak int, since time.Time) {
		t.Helper()
		s := since
		if err := db.Create(&model.WorkerHealth{
			WorkerID: id, State: string(state), InconclusiveStreak: streak,
			StateSince: &s, UpdatedAt: now,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	seedHealth("open-nocf.example", Open, 0, recentSince)
	seedHealth("degraded-streak.example", Degraded, InconclusiveDecayRounds-1, recentSince)
	seedHealth("degraded-ttl.example", Degraded, 0, ttlSince)
	seedHealth("healthy-idle.example", Healthy, 0, recentSince)

	runID := uuid.New()
	ctx := context.Background()
	// This run has no CF detail rows at all: non-healthy workers must still advance.
	if err := EvaluateRun(ctx, db, runID.String()); err != nil {
		t.Fatal(err)
	}
	load := func(id string) model.WorkerHealth {
		t.Helper()
		var wh model.WorkerHealth
		if err := db.Where("worker_id = ?", id).First(&wh).Error; err != nil {
			t.Fatal(err)
		}
		return wh
	}
	if got := load("open-nocf.example"); got.State != string(Open) || got.InconclusiveStreak != 1 || got.LastEvaluatedRunID != runID.String() {
		t.Fatalf("open missing-CF row not advanced inconclusively: %+v", got)
	}
	if got := load("degraded-streak.example"); got.State != string(Healthy) || got.InconclusiveStreak != 0 || got.LastEvaluatedRunID != runID.String() {
		t.Fatalf("degraded streak decay row did not step to healthy: %+v", got)
	}
	if got := load("degraded-ttl.example"); got.State != string(Healthy) || got.LastEvaluatedRunID != runID.String() {
		t.Fatalf("degraded TTL decay row did not step to healthy: %+v", got)
	}
	if got := load("healthy-idle.example"); got.LastEvaluatedRunID != "" {
		t.Fatalf("healthy worker without CF detail was touched: %+v", got)
	}

	var historyBefore int64
	if err := db.Model(&model.WorkerHealthHistory{}).Count(&historyBefore).Error; err != nil {
		t.Fatal(err)
	}
	if err := EvaluateRun(ctx, db, runID.String()); err != nil {
		t.Fatal(err)
	}
	if got := load("open-nocf.example"); got.InconclusiveStreak != 1 {
		t.Fatalf("replaying same run advanced inconclusive streak twice: %+v", got)
	}
	var historyAfter int64
	if err := db.Model(&model.WorkerHealthHistory{}).Count(&historyAfter).Error; err != nil {
		t.Fatal(err)
	}
	if historyAfter != historyBefore {
		t.Fatalf("replaying same run inserted history: %d -> %d", historyBefore, historyAfter)
	}

	// Next run also has no CF detail: open-nocf reaches streak=2 and moves to half_open.
	nextRun := uuid.New()
	if err := EvaluateRun(ctx, db, nextRun.String()); err != nil {
		t.Fatal(err)
	}
	if got := load("open-nocf.example"); got.State != string(HalfOpen) || got.InconclusiveStreak != 0 || got.LastEvaluatedRunID != nextRun.String() {
		t.Fatalf("second inconclusive round should step open -> half_open: %+v", got)
	}
}

func TestEvaluateRunHistoryRecordsAirMedRatioAndEntryCount(t *testing.T) {
	db := openWorkerHealthTestDB(t)
	now := time.Now().UTC()
	selfSrc := model.Source{ID: uuid.New(), Type: "node", Content: "self-feed", Origin: "self-built"}
	airSrc := model.Source{ID: uuid.New(), Type: "node", Content: "air-feed", Origin: "paid-airport"}
	if err := db.Create(&[]model.Source{selfSrc, airSrc}).Error; err != nil {
		t.Fatal(err)
	}
	const sni = "relay.example.com"
	runID := uuid.New()
	for i := 1; i <= 25; i++ {
		id := uuid.New()
		if err := db.Create(&model.Node{
			ID: id, Hash: fmt.Sprintf("cf-%d", i), Server: fmt.Sprintf("192.0.2.%d", i),
			Protocol: "vless", Raw: fmt.Sprintf(`{"servername":%q}`, sni),
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.NodeSource{NodeID: id, SourceID: selfSrc.ID}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.NodeDeepCheck{
			NodeID: id, CheckRunID: runID, AvgLatencyMs: 2000, Source: "direct", CheckedAt: now,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 10; i++ {
		id := uuid.New()
		if err := db.Create(&model.Node{
			ID: id, Hash: fmt.Sprintf("air-%d", i), Server: fmt.Sprintf("air%d.example.invalid", i),
			Protocol: "vless", Raw: `{}`,
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.NodeSource{NodeID: id, SourceID: airSrc.ID}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.NodeDeepCheck{
			NodeID: id, CheckRunID: runID, AvgLatencyMs: 100, Source: "direct", CheckedAt: now,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := EvaluateRun(context.Background(), db, runID.String()); err != nil {
		t.Fatal(err)
	}
	var hist model.WorkerHealthHistory
	if err := db.Where("worker_id = ?", sni).Order("id DESC").First(&hist).Error; err != nil {
		t.Fatal(err)
	}
	if hist.AirMedEff != 100 || hist.EntryCount != 25 || hist.Ratio != 20.0 {
		t.Fatalf("history metrics = AirMedEff:%d EntryCount:%d Ratio:%v, want 100/25/20", hist.AirMedEff, hist.EntryCount, hist.Ratio)
	}
}

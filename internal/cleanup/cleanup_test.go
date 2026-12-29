package cleanup

import (
	"context"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/pgtest"
	"github.com/Eiyuuzaki/paily-on-nas/internal/scoring"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type cleanupRebuildCounter struct{ calls int }

func (r *cleanupRebuildCounter) TriggerRebuild(context.Context) { r.calls++ }

func TestSilentSubscriptionCleanupSQLite(t *testing.T) {
	checkSilentSubscriptionCleanup(t, openCleanupSQLite(t))
}

func openCleanupSQLite(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = pool.Close() })
	if err := db.AutoMigrate(&model.Config{}, &model.Source{}, &model.SourceFetchHistory{},
		&model.FetchInbox{}, &model.Node{}, &model.NodeSource{}, &model.NodeTagScore{},
		&model.NodeInitialCheck{}, &model.NodeDeepCheck{}, &model.NodeTimeHealth{}, &model.UrgentCheck{},
		&model.CheckerRun{}, &model.CheckWork{}); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestSilentSubscriptionCleanupPostgres(t *testing.T) {
	checkSilentSubscriptionCleanup(t, pgtest.Open(t))
}

func checkSilentSubscriptionCleanup(t *testing.T, db *gorm.DB) {
	t.Helper()
	now := time.Now().UTC()
	stale := model.Source{ID: uuid.New(), Content: "stale", ContentHash: model.ContentHashFor("stale"),
		Type: "subscribe", Status: "active", CreatedAt: now.Add(-30 * 24 * time.Hour)}
	fresh := model.Source{ID: uuid.New(), Content: "fresh", ContentHash: model.ContentHashFor("fresh"),
		Type: "subscribe", Status: "active", CreatedAt: now}
	insert := func(row any) {
		t.Helper()
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	insert(&stale)
	insert(&fresh)
	insert(&model.SourceFetchHistory{SourceID: stale.ID, Success: true, FetchedAt: stale.CreatedAt})
	refresh := &cleanupRebuildCounter{}
	scorer := scoring.NewService(db)
	run := func(status string, calls int) {
		t.Helper()
		if _, err := doCleanup(t.Context(), db, refresh, scorer); err != nil {
			t.Fatal(err)
		}
		var got model.Source
		if err := db.First(&got, "id = ?", stale.ID).Error; err != nil {
			t.Fatal(err)
		}
		if got.Status != status || refresh.calls != calls {
			t.Fatalf("status=%s rebuilds=%d, want %s and %d", got.Status, refresh.calls, status, calls)
		}
	}
	// The sweep must see the last old history row before pruning it.
	// Without a recent success, this row protects the only candidate.
	run("active", 0)
	var count int64
	if err := db.Model(&model.SourceFetchHistory{}).Where("source_id = ?", stale.ID).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("old histories=%d, err=%v", count, err)
	}

	// Once fetching resumes, the real node service should remove only
	// exclusive nodes, preserve shared ones and invalidate the cache once.
	insert(&model.SourceFetchHistory{SourceID: fresh.ID, Success: true, FetchedAt: now})
	exclusive, shared := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{exclusive, shared} {
		insert(&model.Node{ID: id, Hash: id.String(), Server: "fixture.example", Protocol: "http", Alive: true})
		insert(&model.NodeSource{NodeID: id, SourceID: stale.ID})
	}
	insert(&model.NodeSource{NodeID: shared, SourceID: fresh.ID})
	run("dead", 1)
	run("dead", 1)
	var remaining []model.Node
	if err := db.Where("id IN ?", []uuid.UUID{shared, exclusive}).Find(&remaining).Error; err != nil || len(remaining) != 1 || remaining[0].ID != shared {
		t.Fatalf("remaining fixture nodes=%d, err=%v", len(remaining), err)
	}
	var mappings []model.NodeSource
	if err := db.Where("source_id IN ?", []uuid.UUID{stale.ID, fresh.ID}).Find(&mappings).Error; err != nil ||
		len(mappings) != 1 || mappings[0].SourceID != fresh.ID || mappings[0].NodeID != shared {
		t.Fatalf("remaining fixture mappings=%d, err=%v", len(mappings), err)
	}
}

func TestCleanupTimeWindowsSQLite(t *testing.T) {
	checkCleanupTimeWindows(t, openCleanupSQLite(t))
}

func TestCleanupTimeWindowsPostgres(t *testing.T) {
	checkCleanupTimeWindows(t, pgtest.Open(t))
}

func checkCleanupTimeWindows(t *testing.T, db *gorm.DB) {
	t.Helper()
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	cutoff := now.Add(-7 * 24 * time.Hour)
	east := time.FixedZone("east", 8*3600)
	west := time.FixedZone("west", -10*3600)
	older := cutoff.Add(-time.Hour).In(east)
	recent := cutoff.Add(time.Hour).In(west)
	insert := func(v any) {
		t.Helper()
		if err := db.Create(v).Error; err != nil {
			t.Fatal(err)
		}
	}
	id := uuid.New()
	insert(&model.Node{ID: id, Hash: id.String(), Alive: true})
	for _, at := range []time.Time{older, recent} {
		insert(&model.NodeInitialCheck{NodeID: id, LatencyMs: 10, CheckedAt: at})
	}
	if err := stampEverSucceeded(ctx, db); err != nil {
		t.Fatal(err)
	}
	var got model.Node
	if err := db.First(&got, "id = ?", id).Error; err != nil || got.LastSuccessAt == nil || !got.LastSuccessAt.Equal(recent) {
		t.Errorf("last success is not the most recent instant: %v", err)
	}
	if err := refreshTimeHealth(ctx, db); err != nil {
		t.Fatal(err)
	}
	var hours []model.NodeTimeHealth
	if err := db.Find(&hours).Error; err != nil || len(hours) != 1 || hours[0].Hour != recent.UTC().Hour() || hours[0].AliveCount != 1 {
		t.Errorf("seven-day health used the wrong UTC bucket: %v", err)
	}
	for _, rule := range []string{"stale", "exhausted", "never", "checks"} {
		t.Run(rule, func(t *testing.T) {
			tx := db.Begin()
			if tx.Error != nil {
				t.Fatal(tx.Error)
			}
			defer tx.Rollback()
			var ids []uuid.UUID
			for _, eligible := range []bool{true, false} {
				id := uuid.New()
				ids = append(ids, id)
				success, probe := recent, now
				if eligible {
					success = older
				}
				n := model.Node{ID: id, Hash: id.String(), CreatedAt: success, Alive: false}
				if rule == "stale" || rule == "exhausted" {
					n.EverSucceeded, n.LastSuccessAt = true, &success
				}
				if rule == "checks" {
					probe = probeCutoff(now).Add(-time.Hour).In(east)
					if eligible {
						probe = probeCutoff(now).Add(time.Hour).In(west)
					}
				}
				if err := tx.Create(&n).Error; err != nil {
					t.Fatal(err)
				}
				if err := tx.Create(&model.NodeInitialCheck{NodeID: id, LatencyMs: -1, CheckedAt: probe}).Error; err != nil {
					t.Fatal(err)
				}
			}
			var err error
			switch rule {
			case "stale":
				_, err = archiveStaleDeadNodes(ctx, tx, cutoff)
			case "exhausted":
				_, err = archiveExhaustedNodes(ctx, tx, cutoff, 1)
			case "never":
				_, err = archiveNeverAliveNodes(ctx, tx, cutoff)
			case "checks":
				_, err = archiveNeverAliveByChecks(ctx, tx, 1)
			}
			if err != nil {
				t.Fatal(err)
			}
			var archived []model.Node
			if err := tx.Where("id IN ? AND archived_at IS NOT NULL", ids).Find(&archived).Error; err != nil || len(archived) != 1 || archived[0].ID != ids[0] {
				t.Errorf("archive chose the wrong side of the time window: %v", err)
			}
		})
	}
}

func TestFetchHistoryPruningComparesInstants(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := db.AutoMigrate(&model.SourceFetchHistory{}); err != nil {
		t.Fatal(err)
	}
	cutoff := time.Now().UTC()
	id := uuid.New()
	rows := []model.SourceFetchHistory{
		{SourceID: id, FetchedAt: cutoff.Add(-time.Microsecond).In(time.FixedZone("east", 8*3600))},
		{SourceID: id, FetchedAt: cutoff.In(time.FixedZone("west", -7*3600))},
		{SourceID: id, FetchedAt: cutoff.Add(time.Microsecond).In(time.FixedZone("west", -7*3600))},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	n, err := deleteOldUintRows[model.SourceFetchHistory](t.Context(), db, "fetched_at", cutoff)
	if err != nil || n != 1 {
		t.Fatalf("pruned=%d want=1 err=%v", n, err)
	}
	var left []model.SourceFetchHistory
	if err := db.Order("id").Find(&left).Error; err != nil || len(left) != 2 || left[0].ID != rows[1].ID || left[1].ID != rows[2].ID {
		t.Fatal("pruning did not preserve both in-window rows")
	}
}

func TestMaxIntAndProbeCutoff(t *testing.T) {
	if got := maxInt(3, 7); got != 7 {
		t.Fatalf("maxInt(3, 7) = %d, want 7", got)
	}
	if got := maxInt(9, 2); got != 9 {
		t.Fatalf("maxInt(9, 2) = %d, want 9", got)
	}
	if got := maxInt(-1, -5); got != -1 {
		t.Fatalf("maxInt(-1, -5) = %d, want -1", got)
	}

	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	want := now.Add(-probeEvidenceWindow)
	if got := probeCutoff(now); !got.Equal(want) {
		t.Fatalf("probeCutoff(%v) = %v, want %v", now, got, want)
	}
}

func TestDeleteOldCheckerRunsPreservesDeadLetters(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file::memory:?cache=shared"), &gorm.Config{
		Logger: logger.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}

	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })

	if err := db.AutoMigrate(&model.CheckerRun{}, &model.CheckWork{}); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	cutoff := now.Add(-7 * 24 * time.Hour)
	old := now.Add(-30 * 24 * time.Hour)
	recent := now.Add(-time.Hour)

	oldPlain := model.CheckerRun{
		ID:          uuid.New(),
		CheckerTag:  "edge",
		NodeCount:   1,
		CompletedAt: old,
	}
	oldFinished := model.CheckerRun{
		ID:          uuid.New(),
		CheckerTag:  "edge",
		NodeCount:   1,
		CompletedAt: old,
	}
	oldDeadLetter := model.CheckerRun{
		ID:          uuid.New(),
		CheckerTag:  "edge",
		NodeCount:   1,
		CompletedAt: old,
	}
	oldUnfinished := model.CheckerRun{
		ID:          uuid.New(),
		CheckerTag:  "edge",
		NodeCount:   1,
		CompletedAt: old,
	}
	recentPlain := model.CheckerRun{
		ID:          uuid.New(),
		CheckerTag:  "edge",
		NodeCount:   1,
		CompletedAt: recent,
	}

	runs := []model.CheckerRun{
		oldPlain,
		oldFinished,
		oldDeadLetter,
		oldUnfinished,
		recentPlain,
	}
	if err := db.Create(&runs).Error; err != nil {
		t.Fatal(err)
	}

	works := []model.CheckWork{
		{
			RunID:      oldFinished.ID,
			CreatedAt:  old,
			FinishedAt: &old,
		},
		{
			RunID:          oldDeadLetter.ID,
			CreatedAt:      old,
			FinishedAt:     &old,
			DeadLetteredAt: &old,
		},
		{
			RunID:     oldUnfinished.ID,
			CreatedAt: old,
		},
	}
	if err := db.Create(&works).Error; err != nil {
		t.Fatal(err)
	}

	deleted, err := deleteOldCheckerRuns(context.Background(), db, cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 2 {
		t.Fatalf("deleted %d checker runs, want 2", deleted)
	}

	var remainingRuns []model.CheckerRun
	if err := db.Find(&remainingRuns).Error; err != nil {
		t.Fatal(err)
	}
	gotRunIDs := make(map[uuid.UUID]struct{}, len(remainingRuns))
	for _, run := range remainingRuns {
		gotRunIDs[run.ID] = struct{}{}
	}
	wantRunIDs := map[uuid.UUID]struct{}{
		oldDeadLetter.ID: {},
		oldUnfinished.ID: {},
		recentPlain.ID:   {},
	}

	assertIDSet := func(name string, got, want map[uuid.UUID]struct{}) {
		if len(got) != len(want) {
			t.Fatalf("%s IDs = %v, want %v", name, got, want)
		}
		for id := range want {
			if _, ok := got[id]; !ok {
				t.Fatalf("%s IDs = %v, want %v", name, got, want)
			}
		}
	}
	assertIDSet("checker_runs", gotRunIDs, wantRunIDs)

	var remainingWorks []model.CheckWork
	if err := db.Find(&remainingWorks).Error; err != nil {
		t.Fatal(err)
	}
	gotWorkRunIDs := make(map[uuid.UUID]struct{}, len(remainingWorks))
	for _, work := range remainingWorks {
		gotWorkRunIDs[work.RunID] = struct{}{}
	}
	wantWorkRunIDs := map[uuid.UUID]struct{}{
		oldDeadLetter.ID: {},
		oldUnfinished.ID: {},
	}

	// If the candidate predicate is reversed to dead_lettered_at IS NULL,
	// oldPlain is excluded and oldDeadLetter is deleted. This assertion set
	// catches that, while the old substring assertion does not.
	assertIDSet("check_works run_id", gotWorkRunIDs, wantWorkRunIDs)
}

func TestDeleteOldCheckRowsPreservesDeadLetterAndUnfinishedRuns(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:cleanup-check-rows?mode=memory&cache=shared"), &gorm.Config{
		Logger: logger.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}

	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })

	if err := db.AutoMigrate(
		&model.CheckWork{},
		&model.NodeInitialCheck{},
		&model.NodeDeepCheck{},
	); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	cutoff := now.Add(-7 * 24 * time.Hour)
	old := now.Add(-30 * 24 * time.Hour)
	deadLetterRunID := uuid.New()
	finishedRunID := uuid.New()
	unfinishedRunID := uuid.New()

	works := []model.CheckWork{
		{RunID: deadLetterRunID, CreatedAt: old, FinishedAt: &old, DeadLetteredAt: &old},
		{RunID: finishedRunID, CreatedAt: old, FinishedAt: &old},
		{RunID: unfinishedRunID, CreatedAt: old},
	}
	if err := db.Create(&works).Error; err != nil {
		t.Fatal(err)
	}

	initial := []model.NodeInitialCheck{
		{NodeID: uuid.New(), CheckRunID: deadLetterRunID, CheckerTag: "edge", LatencyMs: -1, CheckedAt: old},
		{NodeID: uuid.New(), CheckRunID: finishedRunID, CheckerTag: "edge", LatencyMs: -1, CheckedAt: old},
		{NodeID: uuid.New(), CheckRunID: unfinishedRunID, CheckerTag: "edge", LatencyMs: -1, CheckedAt: old},
	}
	deep := []model.NodeDeepCheck{
		{NodeID: uuid.New(), CheckRunID: deadLetterRunID, CheckerTag: "edge", CheckedAt: old},
		{NodeID: uuid.New(), CheckRunID: finishedRunID, CheckerTag: "edge", CheckedAt: old},
		{NodeID: uuid.New(), CheckRunID: unfinishedRunID, CheckerTag: "edge", CheckedAt: old},
	}
	if err := db.Create(&initial).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&deep).Error; err != nil {
		t.Fatal(err)
	}

	deletedInitial, err := deleteOldUintRows[model.NodeInitialCheck](context.Background(), db, "checked_at", cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if deletedInitial != 1 {
		t.Fatalf("deleted initial checks = %d, want 1", deletedInitial)
	}
	deletedDeep, err := deleteOldUintRows[model.NodeDeepCheck](context.Background(), db, "checked_at", cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if deletedDeep != 1 {
		t.Fatalf("deleted deep checks = %d, want 1", deletedDeep)
	}

	for name, table := range map[string]any{
		"initial checks": &model.NodeInitialCheck{},
		"deep checks":    &model.NodeDeepCheck{},
	} {
		var remaining []struct {
			CheckRunID uuid.UUID
		}
		if err := db.Model(table).Select("check_run_id").Scan(&remaining).Error; err != nil {
			t.Fatal(err)
		}
		got := make(map[uuid.UUID]struct{}, len(remaining))
		for _, row := range remaining {
			got[row.CheckRunID] = struct{}{}
		}
		if len(got) != 2 {
			t.Fatalf("%s remain for run IDs %v, want dead-letter and unfinished runs", name, got)
		}
		for _, want := range []uuid.UUID{deadLetterRunID, unfinishedRunID} {
			if _, ok := got[want]; !ok {
				t.Fatalf("%s missing protected run %s: %v", name, want, got)
			}
		}
	}
}

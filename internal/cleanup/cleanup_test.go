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

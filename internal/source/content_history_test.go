package source

import (
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/google/uuid"
)

func TestReplacementStartsNewObservationWindow(t *testing.T) {
	db := g9DB(t)
	ctx := t.Context()
	svc := NewService(db, NoopCleanup{})
	now := time.Now()
	s := g9Source(t, db, now.Add(-30*24*time.Hour))
	if err := db.Model(&s).Update("type", "subscribe").Error; err != nil {
		t.Fatal(err)
	}
	control := g9Source(t, db, now)
	g9Fetch(t, db, control, 4, now)
	g9Fetch(t, db, s, 16, now.Add(-8*24*time.Hour))
	before := s.Content
	name := "rename"
	first, err := svc.Update(ctx, s.ID, &name, nil, &before, nil)
	if err != nil || first.ContentChangedAt != nil {
		t.Fatalf("same content started new window: %v", err)
	}
	order := ListFilter{SortBy: "node_count", SortDir: "desc"}
	g9WantOrder(t, svc, order, s.ID, control.ID)
	next := "https://replacement.example/feed"
	updated, err := svc.Update(ctx, s.ID, nil, nil, &next, nil)
	if err != nil || updated.ContentChangedAt == nil || updated.ContentChangedAt.Before(now) {
		t.Fatalf("missing observation start: %v", err)
	}
	counts, err := svc.LatestFetchNodeCounts(ctx, []uuid.UUID{s.ID, control.ID})
	if err != nil || len(counts) != 1 || counts[control.ID] != 4 {
		t.Fatalf("old count survived: %v, err=%v", counts, err)
	}
	g9WantOrder(t, svc, order, control.ID, s.ID)
	if err := svc.AddFetchHistoryVersioned(ctx, s.ID, false, 0, updated.ContentHash); err != nil {
		t.Fatal(err)
	}
	if dead, err := svc.MarkFetchDeadAndCleanVersioned(ctx, s.ID, updated.ContentHash); dead || err != nil {
		t.Fatalf("first failure marked dead: %v", err)
	}
	if dead, err := CheckNodeDead(ctx, db, s.ID); dead || err != nil {
		t.Fatalf("old mapping window marked dead: %v", err)
	}
	if err := svc.AddFetchHistoryVersioned(ctx, s.ID, true, 8, updated.ContentHash); err != nil {
		t.Fatal(err)
	}
	renamed, err := svc.Update(ctx, s.ID, nil, &name, &next, nil)
	if err != nil || renamed.ContentChangedAt == nil || !renamed.ContentChangedAt.Equal(*updated.ContentChangedAt) {
		t.Fatalf("metadata edit reset window: %v", err)
	}
	counts, err = svc.LatestFetchNodeCounts(ctx, []uuid.UUID{s.ID})
	if err != nil || counts[s.ID] != 8 {
		t.Fatalf("current count not selected: %v, err=%v", counts, err)
	}
	g9WantOrder(t, svc, order, s.ID, control.ID)
	var n int64
	if err := db.Model(&model.SourceFetchHistory{}).Where("source_id = ?", s.ID).Count(&n).Error; err != nil || n != 3 {
		t.Fatalf("history rows = %d, err=%v", n, err)
	}
}

func TestSourceWindowOffsets(t *testing.T) {
	db := g9DB(t)
	svc := NewService(db, NoopCleanup{})
	now := time.Now().UTC().Truncate(time.Millisecond).Add(25 * time.Microsecond)
	s := g9Source(t, db, now.Add(-30*24*time.Hour))
	if err := db.Model(&s).Updates(map[string]any{"type": "subscribe", "content_changed_at": now}).Error; err != nil {
		t.Fatal(err)
	}
	g9Fetch(t, db, s, 7, now.Add(-time.Microsecond).In(time.FixedZone("east", 8*3600)))
	counts, err := svc.LatestFetchNodeCounts(t.Context(), []uuid.UUID{s.ID})
	if err != nil || len(counts) != 0 {
		t.Fatalf("mixed clocks: old count selected, err=%v", err)
	}
	g9Fetch(t, db, s, 8, now.Add(time.Microsecond).In(time.FixedZone("west", -10*3600)))
	counts, err = svc.LatestFetchNodeCounts(t.Context(), []uuid.UUID{s.ID})
	if err != nil || counts[s.ID] != 8 {
		t.Fatalf("mixed clocks: new count missing, err=%v", err)
	}
}

func TestOldVersionCannotEstablishCoverageAfterGrace(t *testing.T) {
	db := g9DB(t)
	ctx := t.Context()
	now := time.Now()
	start := now.Add(-8 * 24 * time.Hour)
	s := g9Source(t, db, now.Add(-30*24*time.Hour))
	if err := db.Model(&s).Updates(map[string]any{"type": "subscribe", "content_changed_at": start}).Error; err != nil {
		t.Fatal(err)
	}
	g9Fetch(t, db, s, 10, start.Add(-time.Hour))
	if err := db.Create(&model.SourceFetchHistory{SourceID: s.ID, FetchedAt: now.Add(-time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	if dead, err := CheckFetchDead(ctx, db, s.ID); err != nil || dead {
		t.Fatalf("previous version established coverage: %v", err)
	}
	if err := db.Create(&model.SourceFetchHistory{SourceID: s.ID, FetchedAt: start.Add(time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	if dead, err := CheckFetchDead(ctx, db, s.ID); err != nil || !dead {
		t.Fatalf("current version failures missed: %v", err)
	}
}

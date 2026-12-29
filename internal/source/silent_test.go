package source

import (
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/pgtest"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func TestSweepSilentSQLite(t *testing.T) {
	db := g9DB(t)
	if err := db.AutoMigrate(&model.FetchInbox{}); err != nil {
		t.Fatal(err)
	}
	checkSilentSweep(t, db)
}

func TestSweepSilentPostgres(t *testing.T) {
	checkSilentSweep(t, pgtest.Open(t))
}

func checkSilentSweep(t *testing.T, db *gorm.DB) {
	t.Helper()
	ctx := t.Context()
	now := time.Now().UTC()
	old := now.Add(-30 * 24 * time.Hour)
	svc := NewService(db, NoopCleanup{})
	makeSub := func(at time.Time, protect bool) model.Source {
		t.Helper()
		content := uuid.NewString()
		s := model.Source{ID: uuid.New(), Content: content, ContentHash: model.ContentHashFor(content), Type: "subscribe", Status: "active", IgnoreDead: protect, CreatedAt: at}
		if err := db.Create(&s).Error; err != nil {
			t.Fatal(err)
		}
		return s
	}
	sweep := func(days, want int) {
		t.Helper()
		got, err := svc.SweepSilentSubscriptions(ctx, now, days)
		if err != nil || got != want {
			t.Fatalf("swept=%d, want=%d err=%v", got, want, err)
		}
	}
	wantStatus := func(s model.Source, status string) {
		t.Helper()
		got, err := svc.Get(ctx, s.ID)
		if err != nil || got.Status != status {
			t.Fatalf("unexpected status, want %s, err %v", status, err)
		}
	}

	a, b := makeSub(old, false), makeSub(old, false)
	protected, fresh := makeSub(old, true), makeSub(now, false)
	sweep(7, 0) // stopped fetcher, no batch retirement
	g9Fetch(t, db, a, 7, old)
	pending := model.FetchInbox{ID: uuid.New(), SourceID: &b.ID, CreatedAt: now, NextAttemptAt: now.Add(time.Hour), Payload: []byte("{}")}
	if err := db.Create(&pending).Error; err != nil {
		t.Fatal(err)
	}
	sweep(7, 0) // old history is still protected during an outage
	// Cleanup uses UTC. The application can write a successful response
	// with another offset, which is still recent evidence of activity.
	g9Fetch(t, db, fresh, 1, now.Add(-time.Hour).In(time.FixedZone("east", 8*3600)))
	sweep(0, 0)
	legacy := model.FetchInbox{ID: uuid.New(), CreatedAt: now, NextAttemptAt: now, Payload: []byte("{}")}
	if err := db.Create(&legacy).Error; err != nil {
		t.Fatal(err)
	}
	sweep(7, 0)
	if err := db.Model(&legacy).Update("processed_at", now).Error; err != nil {
		t.Fatal(err)
	}
	sweep(7, 1)
	wantStatus(a, "dead")
	wantStatus(b, "active")
	wantStatus(protected, "active")
	wantStatus(fresh, "active")

	// The candidate list can become stale during the sweep. Exercise the
	// under-lock checks with pending work, a new result and a content swap.
	check := &silentCheck{cutoff: now.Add(-7 * 24 * time.Hour), inbox: true}
	recheck := func(s model.Source) {
		t.Helper()
		if changed, err := svc.markFetchDeadAndClean(ctx, s.ID, s.ContentHash, check); changed || err != nil {
			t.Fatalf("stale candidate retired=%v, err=%v", changed, err)
		}
		wantStatus(s, "active")
	}
	recheck(b)
	if err := db.Model(&pending).Update("processed_at", now).Error; err != nil {
		t.Fatal(err)
	}
	g9Fetch(t, db, b, 3, now.Add(-time.Minute))
	recheck(b)
	recheck(protected)
	replaced := makeSub(old, false)
	replacement := "https://updated.example/feed"
	if _, err := svc.Update(ctx, replaced.ID, nil, nil, &replacement, nil); err != nil {
		t.Fatal(err)
	}
	recheck(replaced)
	sweep(7, 0)

	items := make([]model.Source, silentBatch+1)
	for i := range items {
		text := uuid.NewString()
		items[i] = model.Source{ID: uuid.New(), Type: "subscribe", Content: text, ContentHash: model.ContentHashFor(text), CreatedAt: old}
	}
	if err := db.Create(&items).Error; err != nil {
		t.Fatal(err)
	}
	sweep(7, silentBatch)
	sweep(7, 1)
	sweep(7, 0)
}

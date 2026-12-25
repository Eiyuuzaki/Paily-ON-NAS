package fetcher

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/pgtest"
	"github.com/Eiyuuzaki/paily-on-nas/internal/node"
	"github.com/Eiyuuzaki/paily-on-nas/internal/source"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// The head-selection query must work on SQLite as well as PostgreSQL: the
// friend's FILTER-based form was rewritten with NOT EXISTS for that reason.
// Invalid payloads make the selected row observable (it is marked processed).
func TestInboxHeadSelectionSQLite(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "head.db")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.FetchInbox{}); err != nil {
		t.Fatal(err)
	}
	h := NewHandler(nil, nil, nil, nil, db)
	ctx := context.Background()
	now := time.Now()
	a, b := uuid.New(), uuid.New()
	mk := func(src *uuid.UUID, pos int64, due time.Time) uuid.UUID {
		id := uuid.New()
		row := model.FetchInbox{
			ID: id, CreatedAt: now, SourceID: src, QueuePosition: pos,
			Payload: []byte("{"), NextAttemptAt: due,
		}
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		return id
	}
	selected := func() uuid.UUID {
		t.Helper()
		var before []uuid.UUID
		if err := db.Model(&model.FetchInbox{}).Where("processed_at IS NOT NULL").Pluck("id", &before).Error; err != nil {
			t.Fatal(err)
		}
		seen := make(map[uuid.UUID]bool, len(before))
		for _, id := range before {
			seen[id] = true
		}
		more, err := h.processInboxNext(ctx)
		// R11: invalid payloads are consumed terminally with no error.
		if !more || err != nil {
			t.Fatalf("processInboxNext more=%v err=%v, want invalid-payload selection", more, err)
		}
		var after []uuid.UUID
		if err := db.Model(&model.FetchInbox{}).Where("processed_at IS NOT NULL").Pluck("id", &after).Error; err != nil {
			t.Fatal(err)
		}
		for _, id := range after {
			if !seen[id] {
				return id
			}
		}
		t.Fatal("no row was selected")
		return uuid.Nil
	}

	legacy := mk(nil, 0, now)
	a1 := mk(&a, 1, now)
	a2 := mk(&a, 2, now)
	b1 := mk(&b, 3, now)
	for _, want := range []uuid.UUID{legacy, a1, a2, b1} {
		if got := selected(); got != want {
			t.Fatalf("selected %s, want %s", got, want)
		}
	}

	// A delayed head blocks later rows from its own source only.
	delayed := mk(&a, 4, now.Add(time.Hour))
	blocked := mk(&a, 5, now)
	other := mk(&b, 6, now)
	if got := selected(); got != other {
		t.Fatalf("selected %s, want other source %s", got, other)
	}
	if more, err := h.processInboxNext(ctx); more || err != nil {
		t.Fatalf("blocked source leaked: more=%v err=%v (delayed=%s blocked=%s)", more, err, delayed, blocked)
	}
}

// Friend item 04 on real PostgreSQL: a failed usage write retries the same
// snapshot before later same-source snapshots, while other sources proceed;
// a deleted source's queued snapshot is discarded without orphan history.
func TestOrderedUsageAndDeletedSource(t *testing.T) {
	d := pgtest.Open(t)
	ctx := context.Background()
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	svc := source.NewService(d, node.NewService(d))
	h := NewHandler(svc, node.NewUpsertService(d), nil, nil, d)
	r := gin.New()
	r.POST("/results", h.PostResults)
	a, b := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{a, b} {
		must(d.Create(&model.Source{ID: id, Type: "subscribe", Content: id.String(), ContentHash: model.ContentHashFor(id.String()), Upload: 10, Total: 1000, IgnoreDead: true}).Error)
	}
	item := func(id uuid.UUID, n int) string {
		return fmt.Sprintf(`{"source_id":"%s","nodes":[],"success":true,"usage_info":{"upload":%d,"total":1000}}`, id, n)
	}
	post := func(body string, want int) {
		t.Helper()
		w := postFetchResults(t, r, `{"results":[`+body+`]}`)
		if w.Code != want {
			t.Fatal(w.Code, w.Body)
		}
	}
	post(item(a, 20)+","+item(a, 30)+","+item(b, 15), 200)
	must(d.Exec("ALTER TABLE source_traffic_daily ADD CONSTRAINT fail_once CHECK(false)").Error)
	if _, err := h.processInboxNext(ctx); err == nil {
		t.Fatal("expected usage rollback")
	}
	var first model.FetchInbox
	must(d.Order("queue_position").First(&first).Error)
	if first.ProcessedAt != nil || first.Attempts != 1 || len(first.Payload) == 0 {
		t.Fatal("failed report lost")
	}
	must(d.Exec("ALTER TABLE source_traffic_daily DROP CONSTRAINT fail_once").Error)
	must(svc.Delete(ctx, b))
	consume := func(want bool) {
		t.Helper()
		got, e := h.processInboxNext(ctx)
		must(e)
		if got != want {
			t.Fatalf("got work %v want %v", got, want)
		}
	}
	consume(true)  // b's snapshot: source deleted, discarded
	consume(false) // a's second snapshot stays behind the delayed head
	var count int64
	must(d.Model(&model.SourceFetchHistory{}).Where("source_id=?", b).Count(&count).Error)
	if count != 0 {
		t.Fatal("orphan")
	}
	must(d.Model(&first).Update("next_attempt_at", time.Now().Add(-time.Minute)).Error)
	consume(true)
	var s model.Source
	must(d.First(&s, "id=?", a).Error)
	if s.Upload != 20 {
		t.Fatal(s.Upload)
	}
	consume(true)
	consume(false)
	var sum int64
	must(d.Raw("SELECT sum(upload) FROM source_traffic_daily WHERE source_id=?", a).Scan(&sum).Error)
	must(d.Model(&model.SourceFetchHistory{}).Where("source_id=?", a).Count(&count).Error)
	if sum != 20 || count != 2 {
		t.Fatal(sum, count)
	}
}

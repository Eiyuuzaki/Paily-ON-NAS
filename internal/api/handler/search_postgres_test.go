package handler

import (
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cfhealth"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/pgtest"
	"github.com/Eiyuuzaki/paily-on-nas/internal/source"
	"github.com/google/uuid"
)

func TestPostgresSearchAndCounts(t *testing.T) {
	db := pgtest.Open(t)
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	sources := []model.Source{
		{ID: uuid.New(), Type: "subscribe", Identifier: "alpha", Content: "https://example.invalid/a", ContentHash: uuid.NewString(), Priority: 2},
		{ID: uuid.New(), Type: "subscribe", Identifier: "beta", Content: "https://example.invalid/b", ContentHash: uuid.NewString(), Priority: 1},
		{ID: uuid.New(), Type: "subscribe", Identifier: "empty", Content: "https://example.invalid/c", ContentHash: uuid.NewString()},
	}
	must(db.Create(&sources).Error)
	a, b := sources[0].ID, sources[1].ID
	now := time.Now().UTC()
	nodes := make([]model.Node, 260)
	var links []model.NodeSource
	for i := range nodes {
		n := model.Node{ID: uuid.New(), Hash: uuid.NewString(), Raw: "{}", Server: "example.invalid", Protocol: "http", Alive: i%2 == 0}
		if i == 0 {
			n.ArchivedAt = &now
		}
		nodes[i] = n
		links = append(links, model.NodeSource{NodeID: n.ID, SourceID: a})
		if i == 2 {
			links = append(links, model.NodeSource{NodeID: n.ID, SourceID: b})
		}
	}
	must(db.CreateInBatches(&nodes, 50).Error)
	must(db.Create(&links).Error)
	history := []model.SourceFetchHistory{
		{SourceID: a, Success: true, NodeCount: 30, FetchedAt: now},
		{SourceID: a, Success: true, NodeCount: 5, FetchedAt: now},
		{SourceID: b, Success: true, NodeCount: 10, FetchedAt: now},
		{SourceID: a, Success: false, NodeCount: 99, FetchedAt: now},
	}
	must(db.Create(&history).Error)
	svc := source.NewService(db, nil)
	counts, err := svc.CurrentNodeCounts(ctx, []uuid.UUID{a, b})
	must(err)
	if counts[a].Total != 259 || counts[a].Alive != 129 || counts[b].Total != 1 || counts[b].Alive != 1 {
		t.Fatal("shared or archived counts")
	}
	for _, dir := range []string{"asc", "desc"} {
		rows, total, err := svc.List(ctx, source.ListFilter{SortBy: "node_count", SortDir: dir, Limit: 10})
		must(err)
		first := a
		if dir == "desc" {
			first = b
		}
		if total != 3 || len(rows) != 3 || rows[0].ID != first || rows[2].ID != sources[2].ID {
			t.Fatal("unstable latest-success ordering")
		}
	}
	selected, err := previewNodes(ctx, db, "SourcePriority == 2", 300)
	must(err)
	if len(selected) != 259 {
		t.Fatalf("across batches: %d", len(selected))
	}
	selected, err = previewNodes(ctx, db, "len(Sources) == 2 && Alive", 101)
	must(err)
	if len(selected) != 1 || selected[0].ID != nodes[2].ID {
		t.Fatal("shared source match")
	}
	result, err := previewSources(ctx, db, "Identifier == 'alpha'", 101)
	must(err)
	if len(result) != 1 || result[0].ID != a {
		t.Fatal("source preview")
	}
	checkSourceWriteCounts(t, db)
	checkPageLimits(t, db)
}

func TestPostgresHealthVersion(t *testing.T) {
	db := pgtest.Open(t)
	legacy := model.CFAccount{ID: uuid.New(), Name: "fixture"}
	if err := db.Exec("INSERT INTO cf_accounts (id,name,enabled,health,updated_at) VALUES (?,?,true,'ok',NULL)", legacy.ID, legacy.Name).Error; err != nil {
		t.Fatal(err)
	}
	n, err := cfhealth.RefreshAll(t.Context(), db)
	if err != nil || n != 1 {
		t.Fatalf("legacy refresh count %d err=%v", n, err)
	}
	var fresh model.CFAccount
	if err := db.First(&fresh, "id = ?", legacy.ID).Error; err != nil {
		t.Fatal(err)
	}
	if fresh.Health != cfhealth.Unknown || fresh.LastCheckAt == nil || fresh.UpdatedAt.IsZero() {
		t.Fatal("missing new version")
	}
	if stored, err := cfhealth.StoreHealth(db, legacy, "down", time.Now()); err != nil || stored {
		t.Fatalf("stale result stored=%v, err=%v", stored, err)
	}
	if stored, err := cfhealth.StoreHealth(db, fresh, "ok", time.Now()); err != nil || !stored {
		t.Fatalf("new result stored=%v, err=%v", stored, err)
	}
}

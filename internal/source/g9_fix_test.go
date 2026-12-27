package source

import (
	"context"
	"path/filepath"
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

func g9DB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "g9.db")),
		&gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(
		&model.Source{}, &model.NodeSource{}, &model.NodeInitialCheck{},
		&model.SourceFetchHistory{}, &model.Config{},
	); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Config{Key: "node_dead_window_days", Value: "4"}).Error; err != nil {
		t.Fatal(err)
	}
	return db
}

func g9Source(t *testing.T, db *gorm.DB, createdAt time.Time) model.Source {
	t.Helper()
	content := uuid.NewString()
	src := model.Source{
		ID:          uuid.New(),
		Type:        "node",
		Content:     content,
		ContentHash: model.ContentHashFor(content),
		Status:      "active",
		CreatedAt:   createdAt,
		UpdatedAt:   createdAt,
	}
	if err := db.Create(&src).Error; err != nil {
		t.Fatal(err)
	}
	return src
}

func g9DeadFixture(t *testing.T, db *gorm.DB, mappingCreatedAt time.Time) (model.Source, uuid.UUID) {
	t.Helper()
	now := time.Now()
	src := g9Source(t, db, now.Add(-10*24*time.Hour))
	nodeID := uuid.New()
	if err := db.Create(&model.NodeSource{
		NodeID: nodeID, SourceID: src.ID, CreatedAt: mappingCreatedAt,
	}).Error; err != nil {
		t.Fatal(err)
	}
	checks := []model.NodeInitialCheck{
		{NodeID: nodeID, LatencyMs: -1, CheckedAt: now.Add(-6 * 24 * time.Hour)},
		{NodeID: nodeID, LatencyMs: -1, CheckedAt: now.Add(-3 * 24 * time.Hour)},
		{NodeID: nodeID, LatencyMs: -1, CheckedAt: now.Add(-time.Hour)},
	}
	if err := db.Create(&checks).Error; err != nil {
		t.Fatal(err)
	}
	return src, nodeID
}

type g9Cleanup struct {
	calls int
}

func (c *g9Cleanup) RemoveSourceMappings(context.Context, uuid.UUID) error {
	c.calls++
	return nil
}

func (c *g9Cleanup) RemoveSourceMappingsTx(context.Context, *gorm.DB, uuid.UUID) error {
	c.calls++
	return nil
}

func TestMarkDeadAndCleanReevaluatesVerdict(t *testing.T) {
	for _, alive := range []bool{true, false} {
		name := "dead control"
		if alive {
			name = "fresh alive check"
		}
		t.Run(name, func(t *testing.T) {
			db := g9DB(t)
			ctx := context.Background()
			src, nodeID := g9DeadFixture(t, db, time.Now().Add(-10*24*time.Hour))
			dead, err := CheckNodeDead(ctx, db, src.ID)
			if err != nil || !dead {
				t.Fatalf("initial verdict = %v, %v; want true, nil", dead, err)
			}
			if alive {
				if err := db.Create(&model.NodeInitialCheck{
					NodeID: nodeID, LatencyMs: 0, CheckedAt: time.Now().UTC(),
				}).Error; err != nil {
					t.Fatal(err)
				}
			}
			cleanup := &g9Cleanup{}
			svc := NewService(db, cleanup)
			changed, err := svc.MarkDeadAndClean(ctx, src.ID)
			if err != nil || changed == alive {
				t.Fatalf("MarkDeadAndClean = %v, %v; want %v, nil", changed, err, !alive)
			}
			got, err := svc.Get(ctx, src.ID)
			if err != nil {
				t.Fatal(err)
			}
			wantStatus, wantCalls := "dead", 1
			if alive {
				wantStatus, wantCalls = "active", 0
			}
			if got.Status != wantStatus || cleanup.calls != wantCalls {
				t.Fatalf("status/calls = %s/%d; want %s/%d", got.Status, cleanup.calls, wantStatus, wantCalls)
			}
		})
	}
	t.Run("deleted source", func(t *testing.T) {
		db := g9DB(t)
		cleanup := &g9Cleanup{}
		changed, err := NewService(db, cleanup).MarkDeadAndClean(context.Background(), uuid.New())
		if err != nil || changed || cleanup.calls != 0 {
			t.Fatalf("missing source: changed=%v err=%v cleanup=%d", changed, err, cleanup.calls)
		}
	})
}

func g9Fetch(t *testing.T, db *gorm.DB, src model.Source, count int, at time.Time) {
	t.Helper()
	if err := db.Create(&model.SourceFetchHistory{
		SourceID: src.ID, Success: true, NodeCount: count, FetchedAt: at,
	}).Error; err != nil {
		t.Fatal(err)
	}
}

func g9WantOrder(t *testing.T, svc *Service, f ListFilter, want ...uuid.UUID) {
	t.Helper()
	got, total, err := svc.List(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) || total != int64(len(want)) {
		t.Fatalf("List length/total = %d/%d; want %d/%d", len(got), total, len(want), len(want))
	}
	for i, id := range want {
		if got[i].ID != id {
			t.Fatalf("List[%d].ID = %s; want %s", i, got[i].ID, id)
		}
	}
}

func TestListNodeCountOrdering(t *testing.T) {
	t.Run("directions and missing success", func(t *testing.T) {
		db := g9DB(t)
		now := time.Now()
		five := g9Source(t, db, now)
		fifty := g9Source(t, db, now)
		ten := g9Source(t, db, now)
		none := g9Source(t, db, now)
		g9Fetch(t, db, five, 5, now)
		g9Fetch(t, db, fifty, 50, now)
		g9Fetch(t, db, ten, 10, now)
		svc := NewService(db, NoopCleanup{})
		g9WantOrder(t, svc, ListFilter{SortBy: "node_count", SortDir: "desc"}, fifty.ID, ten.ID, five.ID, none.ID)
		g9WantOrder(t, svc, ListFilter{SortBy: "node_count", SortDir: "asc"}, five.ID, ten.ID, fifty.ID, none.ID)
	})
	t.Run("ties", func(t *testing.T) {
		db := g9DB(t)
		now := time.Now()
		a, b := g9Source(t, db, now), g9Source(t, db, now)
		if a.ID.String() > b.ID.String() {
			a, b = b, a
		}
		g9Fetch(t, db, a, 10, now)
		g9Fetch(t, db, b, 10, now)
		svc := NewService(db, NoopCleanup{})
		g9WantOrder(t, svc, ListFilter{SortBy: "node_count", SortDir: "desc"}, a.ID, b.ID)
		g9WantOrder(t, svc, ListFilter{SortBy: "node_count", SortDir: "asc"}, a.ID, b.ID)
		g9WantOrder(t, svc, ListFilter{}, a.ID, b.ID)
	})
	t.Run("latest uses maximum id", func(t *testing.T) {
		db := g9DB(t)
		now := time.Now()
		a, b := g9Source(t, db, now), g9Source(t, db, now)
		g9Fetch(t, db, a, 99, now)
		g9Fetch(t, db, b, 50, now)
		svc := NewService(db, NoopCleanup{})
		g9WantOrder(t, svc, ListFilter{SortBy: "node_count", SortDir: "desc"}, a.ID, b.ID)
		g9Fetch(t, db, a, 7, now)
		g9WantOrder(t, svc, ListFilter{SortBy: "node_count", SortDir: "desc"}, b.ID, a.ID)
		g9WantOrder(t, svc, ListFilter{SortBy: "node_count", SortDir: "asc"}, a.ID, b.ID)
		counts, err := svc.LatestFetchNodeCounts(context.Background(), []uuid.UUID{a.ID, b.ID})
		if err != nil {
			t.Fatal(err)
		}
		if counts[a.ID] != 7 || counts[b.ID] != 50 {
			t.Fatalf("LatestFetchNodeCounts = %v; want %s:7, %s:50", counts, a.ID, b.ID)
		}
	})
}

func TestCheckNodeDeadRespectsMappingCreatedAt(t *testing.T) {
	for _, tc := range []struct {
		name string
		age  time.Duration
		want bool
	}{
		{"fresh mapping", 0, false},
		{"old mapping", 10 * 24 * time.Hour, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := g9DB(t)
			src, _ := g9DeadFixture(t, db, time.Now().Add(-tc.age))
			dead, err := CheckNodeDead(context.Background(), db, src.ID)
			if err != nil || dead != tc.want {
				t.Fatalf("CheckNodeDead = %v, %v; want %v, nil", dead, err, tc.want)
			}
		})
	}

	t.Run("legacy zero timestamp", func(t *testing.T) {
		db := g9DB(t)
		src, _ := g9DeadFixture(t, db, time.Now().Add(-10*24*time.Hour))
		if err := db.Model(&model.NodeSource{}).Where("source_id = ?", src.ID).
			Update("created_at", time.Time{}).Error; err != nil {
			t.Fatal(err)
		}
		dead, err := CheckNodeDead(context.Background(), db, src.ID)
		if err != nil || !dead {
			t.Fatalf("CheckNodeDead = %v, %v; want true, nil", dead, err)
		}
	})

	t.Run("newest of multiple mappings", func(t *testing.T) {
		db := g9DB(t)
		src, _ := g9DeadFixture(t, db, time.Now().Add(-10*24*time.Hour))
		if err := db.Create(&model.NodeSource{
			NodeID: uuid.New(), SourceID: src.ID, CreatedAt: time.Now(),
		}).Error; err != nil {
			t.Fatal(err)
		}
		dead, err := CheckNodeDead(context.Background(), db, src.ID)
		if err != nil || dead {
			t.Fatalf("CheckNodeDead = %v, %v; want false, nil", dead, err)
		}
	})
}

func TestG9ListNodeCountPostgresOrderBy(t *testing.T) {
	const subquery = "(SELECT node_count FROM source_fetch_histories" +
		" WHERE source_id = sources.id AND success = true" +
		" ORDER BY id DESC LIMIT 1)"
	const wantTotal int64 = 7

	for _, dir := range []string{"desc", "asc"} {
		t.Run(dir, func(t *testing.T) {
			db := dbtest.Open(t,
				dbtest.Step{
					SQL:     "count",
					Columns: "count",
					Rows:    []dbtest.Row{{wantTotal}},
				},
				dbtest.Step{
					SQL:     `FROM "sources"`,
					Columns: "id",
					Rows:    []dbtest.Row{},
					Check: func(sql string) {
						orderedSubquery := subquery
						if dir == "desc" {
							orderedSubquery += " DESC"
						}
						for _, fragment := range []string{
							"ORDER BY",
							subquery,
							"IS NULL",
							"ORDER BY (" + subquery + " IS NULL)",
							orderedSubquery + `,"id"`,
						} {
							if !strings.Contains(sql, fragment) {
								t.Fatalf("node_count %s SQL missing %q:\n%s",
									dir, fragment, sql)
							}
						}
					},
				},
			)

			s := &Service{db: db}
			sources, total, err := s.List(context.Background(), ListFilter{
				SortBy:  "node_count",
				SortDir: dir,
			})
			if err != nil {
				t.Fatalf("List(node_count %s): %v", dir, err)
			}
			if total != wantTotal {
				t.Fatalf("List total = %d, want %d", total, wantTotal)
			}
			if len(sources) != 0 {
				t.Fatalf("List returned %d sources, want zero", len(sources))
			}
		})
	}
}

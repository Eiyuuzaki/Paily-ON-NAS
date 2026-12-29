package cache

import (
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtime"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

type rebuildInitialCheckFixture struct {
	ID         int
	NodeID     uuid.UUID `gorm:"type:uuid"`
	CheckerTag string
	LatencyMs  int
	CheckedAt  time.Time
}

func (rebuildInitialCheckFixture) TableName() string { return "node_initial_checks" }

type rebuildDeepCheckFixture struct {
	ID              int
	NodeID          uuid.UUID `gorm:"type:uuid"`
	CheckerTag      string
	Source          string
	StreamingResult string
	Metadata        string
	SpeedKbps       int
	CheckedAt       time.Time
	PathCheckedAt   *time.Time `gorm:"column:path_checked_at"`
}

func (rebuildDeepCheckFixture) TableName() string { return "node_deep_checks" }

func TestRebuildQueriesSQLite(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&rebuildInitialCheckFixture{}, &rebuildDeepCheckFixture{}); err != nil {
		t.Fatal(err)
	}

	node, other := uuid.New(), uuid.New()
	cutoff := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	// The older reading has a later wall clock time than the newer one.
	earlier := cutoff.Add(time.Hour).In(time.FixedZone("east", 8*3600))
	latest := cutoff.Add(2 * time.Hour).In(time.FixedZone("west", -10*3600))
	initial := []rebuildInitialCheckFixture{
		{ID: 1, NodeID: node, CheckerTag: "a", LatencyMs: 10, CheckedAt: earlier},
		{ID: 2, NodeID: node, CheckerTag: "a", LatencyMs: 20, CheckedAt: latest},
		{ID: 3, NodeID: node, CheckerTag: "a", LatencyMs: 30, CheckedAt: latest},
		{ID: 4, NodeID: node, CheckerTag: "b", LatencyMs: 40, CheckedAt: earlier},
		{ID: 5, NodeID: other, CheckerTag: "a", LatencyMs: 50, CheckedAt: latest},
	}
	if err := db.Create(&initial).Error; err != nil {
		t.Fatal(err)
	}
	var latencies []rebuildInitialCheckFixture
	if err := db.Raw(rebuildLatencySQL(db.Dialector.Name()), []uuid.UUID{node}).Scan(&latencies).Error; err != nil {
		t.Fatal(err)
	}
	gotLatency := make(map[string]int)
	for _, r := range latencies {
		if r.NodeID != node {
			t.Fatalf("unexpected node in latency results: %s", r.NodeID)
		}
		gotLatency[r.CheckerTag] = r.LatencyMs
	}
	if len(latencies) != 2 || gotLatency["a"] != 30 || gotLatency["b"] != 40 {
		t.Fatalf("latency rows = %+v, want a=30 and b=40", latencies)
	}

	deep := []rebuildDeepCheckFixture{
		{ID: 1, NodeID: node, CheckerTag: "b", Source: "direct", StreamingResult: "aged", SpeedKbps: 100, CheckedAt: cutoff},
		{ID: 2, NodeID: node, CheckerTag: "a", Source: "direct", SpeedKbps: 200, CheckedAt: earlier},
		{ID: 3, NodeID: node, CheckerTag: "a", Source: "direct", SpeedKbps: 300, CheckedAt: earlier},
		{ID: 4, NodeID: node, CheckerTag: "a", Source: "direct", StreamingResult: "tied", CheckedAt: latest},
		{ID: 5, NodeID: node, CheckerTag: "a", Source: "direct", StreamingResult: "latest", Metadata: `{"path_ok":true}`, CheckedAt: latest},
		{ID: 6, NodeID: node, CheckerTag: "a", Source: "proxy", StreamingResult: "proxy", SpeedKbps: 900, CheckedAt: latest.Add(time.Hour)},
		{ID: 7, NodeID: other, CheckerTag: "a", Source: "direct", SpeedKbps: 400, CheckedAt: latest},
	}
	if err := db.Create(&deep).Error; err != nil {
		t.Fatal(err)
	}
	var results []rebuildDeepCheckFixture
	if err := db.Raw(rebuildDeepSQL(db.Dialector.Name()), []uuid.UUID{node}, []uuid.UUID{node}, dbtime.Value(db, cutoff), []uuid.UUID{node}).
		Scan(&results).Error; err != nil {
		t.Fatal(err)
	}
	gotDeep := make(map[string]rebuildDeepCheckFixture)
	for _, r := range results {
		if r.NodeID != node {
			t.Fatalf("unexpected node in deep results: %s", r.NodeID)
		}
		gotDeep[r.CheckerTag] = r
	}
	if a := gotDeep["a"]; a.StreamingResult != "latest" || a.Metadata != `{"path_ok":true}` || a.SpeedKbps != 300 || !a.CheckedAt.Equal(latest) ||
		a.PathCheckedAt == nil || !a.PathCheckedAt.Equal(latest) {
		t.Fatalf("tag a = %+v, want latest direct result and fresh speed 300", a)
	}
	if b := gotDeep["b"]; len(results) != 2 || b.StreamingResult != "aged" || b.SpeedKbps != 0 {
		t.Fatalf("deep rows = %+v, want two tags and no fresh speed for b", results)
	}
}

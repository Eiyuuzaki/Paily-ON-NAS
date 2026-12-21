package cleanup

import (
	"context"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

type timeHealthInitialCheckFixture struct {
	ID        int
	NodeID    uuid.UUID `gorm:"type:uuid"`
	CheckedAt time.Time
	LatencyMs int
}

func (timeHealthInitialCheckFixture) TableName() string { return "node_initial_checks" }

func TestRefreshTimeHealthSQLite(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&timeHealthInitialCheckFixture{}, &model.NodeTimeHealth{}); err != nil {
		t.Fatal(err)
	}

	day := time.Now().UTC().Truncate(24 * time.Hour).AddDate(0, 0, -1)
	nodeID := uuid.New()
	checks := []timeHealthInitialCheckFixture{
		{NodeID: nodeID, CheckedAt: day.Add(3 * time.Hour), LatencyMs: 15},
		{NodeID: nodeID, CheckedAt: day.Add(3*time.Hour + 30*time.Minute), LatencyMs: -1},
		{NodeID: nodeID, CheckedAt: day.Add(21 * time.Hour), LatencyMs: 25},
		{NodeID: nodeID, CheckedAt: day.AddDate(0, 0, -8).Add(3 * time.Hour), LatencyMs: 35},
	}
	if err := db.Create(&checks).Error; err != nil {
		t.Fatal(err)
	}
	if err := refreshTimeHealth(context.Background(), db); err != nil {
		t.Fatal(err)
	}

	var rows []model.NodeTimeHealth
	if err := db.Order("hour").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("got %d buckets, want 2", len(rows))
	}
	if r := rows[0]; r.NodeID != nodeID || r.Hour != 3 || r.AliveCount != 1 || r.TotalCount != 2 {
		t.Fatalf("first bucket = %+v, want hour 3 with 1 alive out of 2", r)
	}
	if r := rows[1]; r.NodeID != nodeID || r.Hour != 21 || r.AliveCount != 1 || r.TotalCount != 1 {
		t.Fatalf("second bucket = %+v, want hour 21 with 1 alive out of 1", r)
	}
}

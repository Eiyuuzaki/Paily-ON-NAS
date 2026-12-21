package scoring

import (
	"context"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

type confidenceNodeFixture struct {
	ID                uuid.UUID `gorm:"type:uuid;primaryKey"`
	LastDirectCheckAt time.Time
	ArchivedAt        *time.Time
	Confidence        string
}

func (confidenceNodeFixture) TableName() string { return "nodes" }

type confidenceDeepCheckFixture struct {
	ID         int
	NodeID     uuid.UUID `gorm:"type:uuid"`
	CheckRunID uuid.UUID `gorm:"type:uuid"`
	CheckedAt  time.Time
	Source     string
}

func (confidenceDeepCheckFixture) TableName() string { return "node_deep_checks" }

func TestRecomputeConfidenceSQLite(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&confidenceNodeFixture{}, &confidenceDeepCheckFixture{}); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	recent, previous, old := now.Add(-time.Hour), now.Add(-4*time.Hour), now.Add(-10*time.Hour)
	high, medium, low := uuid.New(), uuid.New(), uuid.New()
	nodes := []confidenceNodeFixture{
		{ID: high, LastDirectCheckAt: recent, Confidence: ConfidenceUnknown},
		{ID: medium, LastDirectCheckAt: recent, Confidence: ConfidenceUnknown},
		{ID: low, LastDirectCheckAt: old, Confidence: ConfidenceUnknown},
	}
	if err := db.Create(&nodes).Error; err != nil {
		t.Fatal(err)
	}
	mediumRun := uuid.New()
	checks := []confidenceDeepCheckFixture{
		{NodeID: high, CheckRunID: uuid.New(), CheckedAt: recent, Source: "direct"},
		{NodeID: high, CheckRunID: uuid.New(), CheckedAt: previous, Source: "direct"},
		{NodeID: medium, CheckRunID: mediumRun, CheckedAt: recent, Source: "direct"},
		{NodeID: medium, CheckRunID: mediumRun, CheckedAt: recent, Source: "direct"},
		{NodeID: medium, CheckRunID: uuid.New(), CheckedAt: previous, Source: "proxy"},
		{NodeID: low, CheckRunID: uuid.New(), CheckedAt: old, Source: "direct"},
	}
	if err := db.Create(&checks).Error; err != nil {
		t.Fatal(err)
	}
	if err := RecomputeConfidence(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	if err := db.Find(&nodes).Error; err != nil {
		t.Fatal(err)
	}
	want := map[uuid.UUID]string{high: ConfidenceHigh, medium: ConfidenceMedium, low: ConfidenceLow}
	if len(nodes) != len(want) {
		t.Fatalf("got %d nodes, want %d", len(nodes), len(want))
	}
	for _, node := range nodes {
		if node.Confidence != want[node.ID] {
			t.Errorf("node %s: confidence = %q, want %q", node.ID, node.Confidence, want[node.ID])
		}
	}
}

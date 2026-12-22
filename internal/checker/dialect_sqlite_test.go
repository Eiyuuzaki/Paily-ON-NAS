package checker

import (
	"context"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

type sqliteDialectNode struct {
	ID              string `gorm:"primaryKey"`
	Raw             string
	Server          string
	ArchivedAt      *time.Time
	Port            int
	Protocol        string
	RegionSource    string
	RegionCheckedAt *time.Time
}

func (sqliteDialectNode) TableName() string { return "nodes" }

type sqliteDialectInitialCheck struct {
	ID        int64 `gorm:"primaryKey"`
	NodeID    string
	LatencyMS int
	CheckedAt time.Time
}

func (sqliteDialectInitialCheck) TableName() string { return "node_initial_checks" }

func openDialectSQLite(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() {
		_ = sqlDB.Close()
	})
	if err := db.AutoMigrate(&sqliteDialectNode{}, &sqliteDialectInitialCheck{}); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestSQLiteDialectQueries(t *testing.T) {
	db := openDialectSQLite(t)
	nodeID := uuid.New()
	if err := db.Create(&sqliteDialectInitialCheck{
		NodeID:    nodeID.String(),
		LatencyMS: 25,
		CheckedAt: time.Now().UTC(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	var votes []struct {
		NodeID   string
		OkCount  int
		BadCount int
	}
	if err := db.Raw(recentVotesQuery("sqlite"), []string{nodeID.String()}, 60, 24).
		Scan(&votes).Error; err != nil {
		t.Fatalf("recent votes query: %v", err)
	}

	workerID := uuid.New()
	otherID := uuid.New()
	nodes := []sqliteDialectNode{
		{
			ID:       workerID.String(),
			Raw:      `{"server":"backend.example","servername":"worker.example"}`,
			Server:   "fallback.example",
			Port:     443,
			Protocol: "vless",
		},
		{
			ID:       otherID.String(),
			Raw:      `{"server":"backend.example","sni":"other.example"}`,
			Server:   "fallback.example",
			Port:     443,
			Protocol: "vless",
		},
	}
	if err := db.Create(&nodes).Error; err != nil {
		t.Fatal(err)
	}
	rows, err := (&Handler{db: db}).siblingSNIs(context.Background(), "backend.example")
	if err != nil {
		t.Fatalf("sibling SNIs query: %v", err)
	}
	found := false
	for _, row := range rows {
		if row.ID == workerID && row.SNI == "worker.example" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("sibling SNIs did not return the raw servername: %+v", rows)
	}
}

// R10: a present-but-empty raw.server falls back to the server column.
func TestRawServerExprEmptyFallsBackToServerColumn(t *testing.T) {
	db := openDialectSQLite(t)
	emptyID := uuid.New()
	nodes := []sqliteDialectNode{
		{
			ID:       emptyID.String(),
			Raw:      `{"server":"","servername":"empty.example"}`,
			Server:   "fallback.example",
			Port:     443,
			Protocol: "vless",
		},
	}
	if err := db.Create(&nodes).Error; err != nil {
		t.Fatal(err)
	}
	rows, err := (&Handler{db: db}).siblingSNIs(context.Background(), "fallback.example")
	if err != nil {
		t.Fatalf("sibling SNIs query: %v", err)
	}
	found := false
	for _, row := range rows {
		if row.ID == emptyID {
			found = true
		}
	}
	if !found {
		t.Fatalf("empty raw.server node not grouped under server column: %+v", rows)
	}
	rows, err = (&Handler{db: db}).siblingSNIs(context.Background(), "")
	if err != nil {
		t.Fatalf("sibling SNIs empty query: %v", err)
	}
	for _, row := range rows {
		if row.ID == emptyID {
			t.Fatalf("empty raw.server node grouped under empty backend: %+v", rows)
		}
	}
}

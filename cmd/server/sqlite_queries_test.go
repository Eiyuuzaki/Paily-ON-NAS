package main

import (
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

type ipscanNodeFixture struct {
	ID         int
	Server     string
	Raw        string
	ArchivedAt *time.Time
}

func (ipscanNodeFixture) TableName() string { return "nodes" }

func TestIPScanInUseQuerySQLite(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&ipscanNodeFixture{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	nodes := []ipscanNodeFixture{
		{Server: "192.0.2.1", Raw: `{"name":"CF-one"}`},
		{Server: "192.0.2.1", Raw: `{"name":"CF-two"}`},
		{Server: "192.0.2.2", Raw: `{"name":"CF-broken"`},
		{Server: "192.0.2.3", Raw: `{"name":"other"}`},
		{Server: "192.0.2.4", Raw: `{"name":"CF-archived"}`, ArchivedAt: &now},
	}
	if err := db.Create(&nodes).Error; err != nil {
		t.Fatal(err)
	}
	var servers []string
	if err := db.Raw(ipscanInUseQuery(db.Dialector.Name())).Scan(&servers).Error; err != nil {
		t.Fatal(err)
	}
	if len(servers) != 1 || servers[0] != "192.0.2.1" {
		t.Fatalf("in-use servers = %v, want [192.0.2.1]", servers)
	}
}

type healthTrendRunFixture struct {
	ID          uuid.UUID `gorm:"type:uuid;primaryKey"`
	CompletedAt time.Time
}

func (healthTrendRunFixture) TableName() string { return "checker_runs" }

type healthTrendCheckFixture struct {
	ID         int
	CheckRunID uuid.UUID `gorm:"type:uuid"`
	LatencyMs  int
}

func (healthTrendCheckFixture) TableName() string { return "node_initial_checks" }

func TestHealthTrendSQLite(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&healthTrendRunFixture{}, &healthTrendCheckFixture{}); err != nil {
		t.Fatal(err)
	}

	cutoff := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	even, dead, expired := uuid.New(), uuid.New(), uuid.New()
	runs := []healthTrendRunFixture{
		{ID: even, CompletedAt: cutoff.Add(time.Hour)},
		{ID: dead, CompletedAt: cutoff.Add(2 * time.Hour)},
		{ID: expired, CompletedAt: cutoff.Add(-time.Hour)},
	}
	if err := db.Create(&runs).Error; err != nil {
		t.Fatal(err)
	}
	checks := []healthTrendCheckFixture{
		{CheckRunID: even, LatencyMs: 21},
		{CheckRunID: even, LatencyMs: 10},
		{CheckRunID: even, LatencyMs: -1},
		{CheckRunID: dead, LatencyMs: -1},
		{CheckRunID: expired, LatencyMs: 2},
	}
	if err := db.Create(&checks).Error; err != nil {
		t.Fatal(err)
	}

	var rows []healthTrendRunRow
	if err := db.Raw(healthTrendSQL(db.Dialector.Name()), cutoff).Scan(&rows).Error; err != nil {
		t.Fatal(err)
	}
	var latencies []healthTrendLatencyRow
	if err := db.Raw(healthTrendLatenciesSQL, cutoff).Scan(&latencies).Error; err != nil {
		t.Fatal(err)
	}
	fillHealthTrendP50(rows, latencies)
	if len(rows) != 2 || len(latencies) != 2 {
		t.Fatalf("got %d runs and %d samples, want 2 runs and 2 samples", len(rows), len(latencies))
	}
	if r := rows[0]; r.RunID != even || r.NodeCount != 3 || r.Alive != 2 || r.P50Latency == nil || *r.P50Latency != 15.5 {
		t.Fatalf("first run = %+v, want 3 checks, 2 alive and p50 15.5", r)
	}
	if r := rows[1]; r.RunID != dead || r.NodeCount != 1 || r.Alive != 0 || r.P50Latency != nil {
		t.Fatalf("second run = %+v, want 1 check, 0 alive and nil p50", r)
	}
}

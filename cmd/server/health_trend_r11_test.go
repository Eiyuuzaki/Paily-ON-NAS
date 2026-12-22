package main

import (
	"context"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func TestQueryHealthTrendSQLite(t *testing.T) {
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

	rows, err := queryHealthTrend(context.Background(), db, cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("got %d runs, want 2", len(rows))
	}
	if r := rows[0]; r.RunID != even || r.NodeCount != 3 || r.Alive != 2 || r.P50Latency == nil || *r.P50Latency != 15.5 {
		t.Fatalf("first run = %+v, want 3 checks, 2 alive and p50 15.5", r)
	}
	if r := rows[1]; r.RunID != dead || r.NodeCount != 1 || r.Alive != 0 || r.P50Latency != nil {
		t.Fatalf("second run = %+v, want 1 check, 0 alive and nil p50", r)
	}
}

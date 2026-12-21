package entryip

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Audit C9: the representative address must lie inside the requested CIDR,
// including ranges too small to hold a .1 address.
func TestRepresentativeIPStaysInRange(t *testing.T) {
	cases := map[string]string{
		"104.19.0.0/24":    "104.19.0.1",
		"104.19.0.128/25":  "104.19.0.129",
		"104.19.0.5/32":    "104.19.0.5",
		"2606:4700::/32":   "2606:4700::1",
		"2606:4700::1/128": "2606:4700::1",
		"2606:4700::2/127": "2606:4700::3",
		"104.19.0.7":       "104.19.0.7",
		"104.19.0.255":     "",
		"not-a-cidr":       "",
	}
	for in, want := range cases {
		if got := representativeIP(in); got != want {
			t.Errorf("representativeIP(%q) = %q, want %q", in, got, want)
		}
	}
}

// B3 regression: entry_ips.rtt_ms is a NOT NULL column, so the passive
// upsert must never bind NULL. In an all-failed window (median NULL) a new
// entry is inserted with rtt_ms = 0 and an existing entry keeps its measured
// latency; a measured median still updates it.
func TestUpsertPassiveEntryAllFailedWindow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "entryip.sqlite")
	db, err := gorm.Open(sqlite.Open(path), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	if err := db.AutoMigrate(&model.EntryIP{}); err != nil {
		t.Fatalf("migrate entry_ips: %v", err)
	}
	ctx := context.Background()
	now := time.Now()

	// Scenario 1: brand-new IP, no successful probe in the window — the row
	// is inserted with rtt_ms = 0 instead of failing the NOT NULL constraint.
	if err := upsertPassiveEntry(ctx, db, "104.19.0.1", sql.NullInt64{}, 0.25, 4, now); err != nil {
		t.Fatalf("insert new IP with NULL median: %v", err)
	}
	// A fresh destination per read: GORM adds the destination's primary key
	// to the query, so reusing a populated struct would AND in the old ip.
	var inserted model.EntryIP
	if err := db.Where("ip = ?", "104.19.0.1").First(&inserted).Error; err != nil {
		t.Fatalf("read new row: %v", err)
	}
	if inserted.RTTMs != 0 || inserted.Samples != 4 || inserted.SuccessRate != 0.25 {
		t.Fatalf("new IP row: rtt_ms=%d samples=%d success=%v, want 0/4/0.25", inserted.RTTMs, inserted.Samples, inserted.SuccessRate)
	}

	// Scenario 2: existing IP measured at 50 ms meets another all-failed
	// window — the update must succeed and preserve rtt_ms = 50, only
	// refreshing samples/success/measured_at.
	seed := model.EntryIP{IP: "104.19.0.2", RTTMs: 50, SuccessRate: 1, Samples: 2, MeasuredAt: now.Add(-time.Hour)}
	if err := db.Create(&seed).Error; err != nil {
		t.Fatalf("seed existing IP: %v", err)
	}
	if err := upsertPassiveEntry(ctx, db, "104.19.0.2", sql.NullInt64{}, 0, 3, now); err != nil {
		t.Fatalf("upsert existing IP with NULL median: %v", err)
	}
	var updated model.EntryIP
	if err := db.Where("ip = ?", "104.19.0.2").First(&updated).Error; err != nil {
		t.Fatalf("read updated row: %v", err)
	}
	if updated.RTTMs != 50 {
		t.Fatalf("existing IP rtt_ms = %d, want preserved 50", updated.RTTMs)
	}
	if updated.Samples != 3 {
		t.Fatalf("existing IP samples = %d, want refreshed 3", updated.Samples)
	}

	// A measured median (>0) does update the stored latency.
	if err := upsertPassiveEntry(ctx, db, "104.19.0.2", sql.NullInt64{Int64: 70, Valid: true}, 0.5, 3, now); err != nil {
		t.Fatalf("upsert existing IP with median: %v", err)
	}
	var remeasured model.EntryIP
	if err := db.Where("ip = ?", "104.19.0.2").First(&remeasured).Error; err != nil {
		t.Fatalf("re-read row: %v", err)
	}
	if remeasured.RTTMs != 70 {
		t.Fatalf("existing IP rtt_ms = %d, want updated 70", remeasured.RTTMs)
	}
}

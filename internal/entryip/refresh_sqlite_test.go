package entryip

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// R3-01/B05-01: RefreshPassive must run on SQLite (no DISTINCT ON,
// percentile_disc, interval arithmetic or paily_safe_jsonb), count a 0ms
// measurement as a success, honor a false path_ok verdict, and treat
// malformed metadata as unchecked instead of aborting.
func TestRefreshPassiveSQLite(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "entryip.sqlite")),
		&gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.Node{}, &model.NodeDeepCheck{}, &model.EntryIP{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	now := time.Now()
	mk := func(server string, lat int, metadata string) {
		id := uuid.New()
		node := model.Node{ID: id, Hash: fmt.Sprintf("h-%s", id), Server: server,
			Protocol: "vless", Raw: "{}"}
		if err := db.Create(&node).Error; err != nil {
			t.Fatalf("node: %v", err)
		}
		chk := model.NodeDeepCheck{NodeID: id, AvgLatencyMs: lat, Metadata: metadata, CheckedAt: now}
		if err := db.Create(&chk).Error; err != nil {
			t.Fatalf("check: %v", err)
		}
	}
	// 192.0.2.1: lats 0 (success), 100 (path_ok false), 200 (malformed
	// metadata → unchecked → success), -1 (failure).
	mk("192.0.2.1", 0, "{}")
	mk("192.0.2.1", 100, `{"path_ok":false}`)
	mk("192.0.2.1", 200, "not json")
	mk("192.0.2.1", -1, "{}")
	// 192.0.2.2: all failed — median absent, success 0.
	mk("192.0.2.2", -1, "{}")

	n, err := RefreshPassive(context.Background(), db, time.Hour)
	if err != nil {
		t.Fatalf("RefreshPassive: %v", err)
	}
	if n != 2 {
		t.Fatalf("refreshed %d entries, want 2", n)
	}
	var e1 model.EntryIP
	if err := db.Where("ip = ?", "192.0.2.1").First(&e1).Error; err != nil {
		t.Fatalf("read entry: %v", err)
	}
	// Discrete median of [0,100,200] = 100; success = 2/4.
	if e1.RTTMs != 100 {
		t.Fatalf("rtt_ms = %d, want 100", e1.RTTMs)
	}
	if e1.SuccessRate != 0.5 {
		t.Fatalf("success_rate = %v, want 0.5", e1.SuccessRate)
	}
	if e1.Samples != 4 {
		t.Fatalf("samples = %d, want 4", e1.Samples)
	}
	var e2 model.EntryIP
	if err := db.Where("ip = ?", "192.0.2.2").First(&e2).Error; err != nil {
		t.Fatalf("read entry: %v", err)
	}
	if e2.SuccessRate != 0 || e2.RTTMs != 0 {
		t.Fatalf("all-failed entry = %+v, want success 0 rtt 0", e2)
	}
}

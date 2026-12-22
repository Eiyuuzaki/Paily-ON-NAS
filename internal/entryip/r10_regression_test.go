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

// R10-15: equivalent textual spellings of one entry IP (surrounding
// space, expanded IPv6, IPv4-mapped form) aggregate into one sample
// set instead of splitting and upserting over each other.
func TestRefreshPassiveMergesEquivalentServerSpellings(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "entryip.sqlite")),
		&gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Node{}, &model.NodeDeepCheck{}, &model.EntryIP{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	mk := func(server string, lat int) {
		id := uuid.New()
		if err := db.Create(&model.Node{
			ID: id, Hash: fmt.Sprintf("h-%s", id), Server: server,
			Protocol: "vless", Raw: "{}",
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.NodeDeepCheck{
			NodeID: id, AvgLatencyMs: lat, Metadata: "{}", CheckedAt: now,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	mk("192.0.2.1", 10)
	mk(" 192.0.2.1 ", 20)
	mk("::ffff:192.0.2.1", 30)
	mk("2001:db8:0:0:0:0:0:1", 40)
	mk("2001:db8::1", 60)

	n, err := RefreshPassive(context.Background(), db, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("refreshed %d entries, want 2 normalized IPs", n)
	}
	var v4 model.EntryIP
	if err := db.Where("ip = ?", "192.0.2.1").First(&v4).Error; err != nil {
		t.Fatal(err)
	}
	if v4.Samples != 3 || v4.RTTMs != 20 {
		t.Fatalf("v4 entry = %+v, want samples 3 median 20", v4)
	}
	var v6 model.EntryIP
	if err := db.Where("ip = ?", "2001:db8::1").First(&v6).Error; err != nil {
		t.Fatal(err)
	}
	if v6.Samples != 2 {
		t.Fatalf("v6 entry = %+v, want samples 2", v6)
	}
}

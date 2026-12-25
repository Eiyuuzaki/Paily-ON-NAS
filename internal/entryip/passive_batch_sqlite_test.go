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

func openPassiveBatchTestDB(t *testing.T, name string) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), name)),
		&gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Node{}, &model.NodeDeepCheck{}, &model.EntryIP{}); err != nil {
		t.Fatal(err)
	}
	return db
}

func seedPassiveNodes(t *testing.T, db *gorm.DB, ips []string, at time.Time, latFn func(i int) int) {
	t.Helper()
	if err := db.Transaction(func(tx *gorm.DB) error {
		nodes := make([]model.Node, len(ips))
		checks := make([]model.NodeDeepCheck, len(ips))
		for i, ip := range ips {
			id := uuid.New()
			nodes[i] = model.Node{
				ID: id, Hash: fmt.Sprintf("h-%s", id), Server: ip, Protocol: "vless", Raw: "{}",
			}
			checks[i] = model.NodeDeepCheck{
				NodeID: id, AvgLatencyMs: latFn(i), Metadata: "{}", Source: "direct", CheckedAt: at,
			}
		}
		if err := tx.Create(&nodes).Error; err != nil {
			return err
		}
		return tx.Create(&checks).Error
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRefreshPassiveBatchedUpsertMultiBatch(t *testing.T) {
	db := openPassiveBatchTestDB(t, "batch.sqlite")
	const count = passiveUpsertBatchSize*2 + 13
	ips := make([]string, count)
	for i := 0; i < count; i++ {
		if i < 254 {
			ips[i] = fmt.Sprintf("192.0.2.%d", i+1)
		} else {
			ips[i] = fmt.Sprintf("198.51.100.%d", i-253)
		}
	}
	now := time.Now()
	seedPassiveNodes(t, db, ips, now, func(i int) int { return 40 + i%50 })
	// Pre-existing scan row: passive refresh must keep source='scan'.
	if err := db.Create(&model.EntryIP{
		IP: ips[1], RTTMs: 999, Source: "scan", SuccessRate: 1, Samples: 1, MeasuredAt: now.Add(-time.Hour),
	}).Error; err != nil {
		t.Fatal(err)
	}

	n, err := RefreshPassive(context.Background(), db, time.Hour)
	if err != nil || n != count {
		t.Fatalf("first RefreshPassive = (%d, %v), want (%d, nil)", n, err, count)
	}
	oldRTT := make(map[string]int, count)
	var rows []model.EntryIP
	if err := db.Find(&rows).Error; err != nil || len(rows) != count {
		t.Fatalf("rows after first refresh = %d, err=%v", len(rows), err)
	}
	for _, r := range rows {
		oldRTT[r.IP] = r.RTTMs
	}

	// Second window: first 100 IPs have an all-failed latest check (median absent),
	// the rest move to 777ms. Add one brand-new all-failed IP (inserted with rtt=0).
	var nodes []model.Node
	if err := db.Order("id").Find(&nodes).Error; err != nil {
		t.Fatal(err)
	}
	// Map node IDs back to servers for exact per-IP fixtures.
	failSet := make(map[string]bool, 100)
	for k := 0; k < 100; k++ {
		failSet[ips[k]] = true
	}
	newChecks := make([]model.NodeDeepCheck, 0, len(nodes))
	later := now.Add(2 * time.Minute)
	for _, node := range nodes {
		lat := 777
		if failSet[node.Server] {
			lat = -1
		}
		newChecks = append(newChecks, model.NodeDeepCheck{
			NodeID: node.ID, AvgLatencyMs: lat, Metadata: "{}", Source: "direct", CheckedAt: later,
		})
	}
	if err := db.Create(&newChecks).Error; err != nil {
		t.Fatal(err)
	}
	newIP := "203.0.113.50"
	seedPassiveNodes(t, db, []string{newIP}, later, func(int) int { return -1 })

	n, err = RefreshPassive(context.Background(), db, 2*time.Hour)
	if err != nil || n != count+1 {
		t.Fatalf("second RefreshPassive = (%d, %v), want (%d, nil)", n, err, count+1)
	}
	for i, ip := range ips {
		var got model.EntryIP
		if err := db.Where("ip = ?", ip).First(&got).Error; err != nil {
			t.Fatal(err)
		}
		if i < 100 {
			if got.RTTMs != oldRTT[ip] || got.SuccessRate != 0 {
				t.Fatalf("all-failed IP %s: rtt=%d (want kept %d) success=%v", ip, got.RTTMs, oldRTT[ip], got.SuccessRate)
			}
		} else if got.RTTMs != 777 {
			t.Fatalf("measured IP %s rtt = %d, want 777", ip, got.RTTMs)
		}
	}
	var scanRow model.EntryIP
	if err := db.Where("ip = ?", ips[1]).First(&scanRow).Error; err != nil {
		t.Fatal(err)
	}
	if scanRow.Source != "scan" {
		t.Fatalf("scan source overwritten: %q", scanRow.Source)
	}
	var newRow model.EntryIP
	if err := db.Where("ip = ?", newIP).First(&newRow).Error; err != nil {
		t.Fatal(err)
	}
	if newRow.RTTMs != 0 || newRow.SuccessRate != 0 {
		t.Fatalf("new all-failed IP row = %+v, want rtt 0 success 0", newRow)
	}
}

func TestRefreshPassiveBatchFailureRollsBackWholeRound(t *testing.T) {
	db := openPassiveBatchTestDB(t, "rollback.sqlite")
	const count = passiveUpsertBatchSize + 10
	ips := make([]string, count)
	for i := 0; i < count; i++ {
		if i < 250 {
			ips[i] = fmt.Sprintf("192.0.2.%d", i+1)
		} else {
			ips[i] = fmt.Sprintf("198.51.100.%d", i-249)
		}
	}
	seedPassiveNodes(t, db, ips, time.Now(), func(int) int { return 80 })
	// Fail on an address sorting into the last chunk so earlier chunks already ran.
	failIP := ips[count-1]
	trigger := fmt.Sprintf(`CREATE TRIGGER fail_passive_insert BEFORE INSERT ON entry_ips
		WHEN NEW.ip = '%s' BEGIN SELECT RAISE(ABORT, 'forced failure'); END`, failIP)
	if err := db.Exec(trigger).Error; err != nil {
		t.Fatal(err)
	}

	n, err := RefreshPassive(context.Background(), db, time.Hour)
	if err == nil {
		t.Fatal("expected forced batch failure to fail RefreshPassive")
	}
	if n != 0 {
		t.Fatalf("failed round returned n=%d, want 0", n)
	}
	var totalRows int64
	if err := db.Model(&model.EntryIP{}).Count(&totalRows).Error; err != nil {
		t.Fatal(err)
	}
	if totalRows != 0 {
		t.Fatalf("rollback left %d entry_ips rows, want 0", totalRows)
	}
}

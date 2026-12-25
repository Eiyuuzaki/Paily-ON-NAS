package traffic

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// R10-8: while a node is temporarily alive=false its proxy matches
// nothing; the baseline must not advance, so the bytes moved during
// the dead window are booked once the node returns instead of being
// permanently skipped.
func TestTrafficBaselineSurvivesTemporaryDeadNode(t *testing.T) {
	var upload, download int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w,
			`{"proxies":{"p1":{"server":"192.0.2.1","port":443,"type":"vless","upload":%d,"download":%d}}}`,
			upload, download)
	}))
	defer srv.Close()

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Node{}, &model.Source{},
		&model.NodeSource{}, &model.SourceTrafficStat{}); err != nil {
		t.Fatal(err)
	}
	nodeID, sourceID := uuid.New(), uuid.New()
	if err := db.Create(&model.Source{
		ID: sourceID, Type: "subscribe", Content: "x", Status: "active",
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Node{
		ID: nodeID, Hash: "h1", Server: "192.0.2.1", Port: 443,
		Protocol: "vless", Raw: "{}", Alive: true,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeSource{NodeID: nodeID, SourceID: sourceID}).Error; err != nil {
		t.Fatal(err)
	}

	r := New(srv.URL, "", db)
	ctx := context.Background()
	upload, download = 100, 200
	r.fetchAndStore(ctx) // baseline
	upload, download = 150, 260
	r.fetchAndStore(ctx) // books 50/60

	if err := db.Model(&model.Node{}).Where("id = ?", nodeID).
		Update("alive", false).Error; err != nil {
		t.Fatal(err)
	}
	upload, download = 400, 700
	r.fetchAndStore(ctx) // dead window: 250/440 must stay pending

	var deadStats []model.SourceTrafficStat
	if err := db.Find(&deadStats).Error; err != nil {
		t.Fatal(err)
	}
	if len(deadStats) != 1 || deadStats[0].Upload != 50 || deadStats[0].Download != 60 {
		t.Fatalf("dead-window stats = %+v, want previous 50/60 snapshot preserved", deadStats)
	}

	if err := db.Model(&model.Node{}).Where("id = ?", nodeID).
		Update("alive", true).Error; err != nil {
		t.Fatal(err)
	}
	upload, download = 450, 760
	r.fetchAndStore(ctx) // books dead-window + new: 300/500

	var stats []model.SourceTrafficStat
	if err := db.Find(&stats).Error; err != nil {
		t.Fatal(err)
	}
	if len(stats) != 1 || stats[0].Upload != 300 || stats[0].Download != 500 {
		t.Fatalf("stats = %+v, want one row 300/500 (dead-window bytes included)", stats)
	}

	// A genuinely complete zero-delta poll still clears stale snapshot rows.
	r.fetchAndStore(ctx)
	stats = nil
	if err := db.Find(&stats).Error; err != nil {
		t.Fatal(err)
	}
	if len(stats) != 0 {
		t.Fatalf("complete zero-delta poll should clear snapshot, got %+v", stats)
	}
}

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

func TestTrafficIncompleteSamplePreservesUncoveredSourceRows(t *testing.T) {
	var up1, down1, up2, down2 int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w,
			`{"proxies":{"p1":{"server":"192.0.2.1","port":443,"type":"vless","upload":%d,"download":%d},"p2":{"server":"192.0.2.2","port":443,"type":"vless","upload":%d,"download":%d}}}`,
			up1, down1, up2, down2)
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
	n1, n2 := uuid.New(), uuid.New()
	s1, s2 := uuid.New(), uuid.New()
	if err := db.Create(&[]model.Source{
		{ID: s1, Type: "subscribe", Content: "x", Status: "active", Priority: 10},
		{ID: s2, Type: "subscribe", Content: "y", Status: "active", Priority: 5},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&[]model.Node{
		{ID: n1, Hash: "h1", Server: "192.0.2.1", Port: 443, Protocol: "vless", Raw: "{}", Alive: true},
		{ID: n2, Hash: "h2", Server: "192.0.2.2", Port: 443, Protocol: "vless", Raw: "{}", Alive: true},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&[]model.NodeSource{
		{NodeID: n1, SourceID: s1}, {NodeID: n2, SourceID: s2},
	}).Error; err != nil {
		t.Fatal(err)
	}

	r := New(srv.URL, "", db)
	ctx := context.Background()
	up1, down1, up2, down2 = 100, 200, 1000, 2000
	r.fetchAndStore(ctx) // baselines
	up1, down1, up2, down2 = 130, 250, 1050, 2080
	r.fetchAndStore(ctx) // books s1=30/50, s2=50/80

	// Node 2 goes dead: its delta is unbooked while node 1 still books traffic.
	if err := db.Model(&model.Node{}).Where("id = ?", n2).Update("alive", false).Error; err != nil {
		t.Fatal(err)
	}
	up1, down1, up2, down2 = 140, 270, 1200, 2300
	r.fetchAndStore(ctx) // books s1=10/20, keeps s2=50/80

	statsFor := func(sid uuid.UUID) (int64, int64) {
		t.Helper()
		var row model.SourceTrafficStat
		if err := db.Where("source_id = ?", sid).First(&row).Error; err != nil {
			t.Fatalf("read source %s stat: %v", sid, err)
		}
		return row.Upload, row.Download
	}
	if u, d := statsFor(s2); u != 50 || d != 80 {
		t.Fatalf("uncovered source row during partial sample = %d/%d, want 50/80", u, d)
	}
	if u, d := statsFor(s1); u != 10 || d != 20 {
		t.Fatalf("covered source row during partial sample = %d/%d, want 10/20", u, d)
	}

	// Node 2 returns: its pending dead-window + new bytes are booked once.
	if err := db.Model(&model.Node{}).Where("id = ?", n2).Update("alive", true).Error; err != nil {
		t.Fatal(err)
	}
	up1, down1, up2, down2 = 145, 280, 1250, 2370
	r.fetchAndStore(ctx) // books s1=5/10, s2=(1250-1050)+(2370-2080)=200/290
	if u, d := statsFor(s2); u != 200 || d != 290 {
		t.Fatalf("recovered source stat = %d/%d, want 200/290", u, d)
	}
	if u, d := statsFor(s1); u != 5 || d != 10 {
		t.Fatalf("source1 after recovery = %d/%d, want 5/10", u, d)
	}
}

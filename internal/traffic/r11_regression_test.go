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

// R11 B-1: stock mihomo reports AdapterType.String() ("Vless",
// "Shadowsocks", "Selector"), not the lowercase config names the node
// table stores. Normalization must cover the individual-type filter
// and both keys, on both sides.
func TestNormalizeProxyTypeAdapterNames(t *testing.T) {
	cases := map[string]string{
		"Vless":        "vless",
		"Vmess":        "vmess",
		"Shadowsocks":  "ss",
		"ShadowsocksR": "ssr",
		"Trojan":       "trojan",
		"Hysteria2":    "hysteria2",
		"WireGuard":    "wireguard",
		"AnyTLS":       "anytls",
		"Socks5":       "socks5",
		"Selector":     "selector",
		"URLTest":      "urltest",
		" ss ":         "ss",
		"vless":        "vless",
	}
	for in, want := range cases {
		if got := normalizeProxyType(in); got != want {
			t.Errorf("normalizeProxyType(%q) = %q, want %q", in, got, want)
		}
	}
	for _, group := range []string{"Selector", "URLTest", "Fallback", "LoadBalance", "Direct", "Reject"} {
		if individualProxyTypes[normalizeProxyType(group)] {
			t.Errorf("group type %q must not pass the individual filter", group)
		}
	}
	for _, individual := range []string{"Vless", "Shadowsocks", "ShadowsocksR", "Trojan", "Hysteria2"} {
		if !individualProxyTypes[normalizeProxyType(individual)] {
			t.Errorf("individual type %q must pass the filter", individual)
		}
	}

	// Keys built from either spelling agree.
	fp := credentialFingerprint("", "pw", "", "", "", "")
	if proxyKey("192.0.2.1", 443, "Shadowsocks", fp) != proxyKey("192.0.2.1", 443, "ss", fp) {
		t.Fatal("proxyKey must fold Shadowsocks and ss together")
	}
	if endpointKey("192.0.2.1", 443, "Vless") != endpointKey("192.0.2.1", 443, "vless") {
		t.Fatal("endpointKey must fold Vless and vless together")
	}

	// A credential-less stock-mihomo proxy attributes to the stored
	// ss node through the endpoint fallback.
	nodeID := uuid.New()
	proxy := mihomoProxy{Server: "192.0.2.1", Port: 443, Type: "Shadowsocks"}
	endpointNodes := map[string][]uuid.UUID{
		endpointKey("192.0.2.1", 443, "ss"): {nodeID},
	}
	gotID, match := matchProxyNode(proxy, map[string]uuid.UUID{}, endpointNodes)
	if gotID != nodeID || match != matchEndpointFallback {
		t.Fatalf("matchProxyNode(Shadowsocks vs ss node) = (%v, %v), want fallback to %v", gotID, match, nodeID)
	}
}

// R11 B-6 (+ B-1 end to end): a first-seen proxy whose first poll hits
// a database failure keeps its baseline, so the next successful poll
// books the bytes moved since first sight instead of treating it as
// first-seen again. The proxy also uses the stock-mihomo type spelling
// against an ss node row.
func TestFirstSeenBaselineSurvivesDatabaseFailure(t *testing.T) {
	var upload, download int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w,
			`{"proxies":{"p1":{"server":"192.0.2.1","port":443,"type":"Shadowsocks","upload":%d,"download":%d}}}`,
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
	// Only the stats table exists: buildNodeMap fails on the missing
	// nodes table, which is exactly the B-6 failure shape.
	if err := db.AutoMigrate(&model.SourceTrafficStat{}); err != nil {
		t.Fatal(err)
	}

	r := New(srv.URL, "", db)
	ctx := context.Background()
	upload, download = 100, 200
	r.fetchAndStore(ctx) // DB failure; baseline must still be seeded
	if len(r.lastCounters) != 1 {
		t.Fatalf("baselines after failed first poll = %v, want the first-seen proxy seeded", r.lastCounters)
	}
	for _, baseline := range r.lastCounters {
		if baseline.counters != [2]int64{100, 200} {
			t.Fatalf("seeded baseline = %v, want [100 200]", baseline.counters)
		}
	}

	// Database recovers; the next poll books 50/60 since first sight.
	if err := db.AutoMigrate(&model.Node{}, &model.Source{}, &model.NodeSource{}); err != nil {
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
		Protocol: "ss", Raw: "{}", Alive: true,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeSource{NodeID: nodeID, SourceID: sourceID}).Error; err != nil {
		t.Fatal(err)
	}
	upload, download = 150, 260
	r.fetchAndStore(ctx)

	var stats []model.SourceTrafficStat
	if err := db.Find(&stats).Error; err != nil {
		t.Fatal(err)
	}
	if len(stats) != 1 || stats[0].Upload != 50 || stats[0].Download != 60 {
		t.Fatalf("stats = %+v, want one row 50/60 booked since first sight", stats)
	}
}

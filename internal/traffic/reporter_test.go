package traffic

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// mihomo reports bytes since its own start, so a stored period is the
// difference between two polls, never the counter itself.
func TestPeriodBytes(t *testing.T) {
	cases := []struct {
		name       string
		seen       bool
		last       [2]int64
		upload     int64
		download   int64
		wantUp     int64
		wantDown   int64
		wantPeriod bool
	}{
		{"first sight only sets a baseline", false, [2]int64{}, 500, 900, 0, 0, false},
		{"steady traffic is the difference", true, [2]int64{500, 900}, 1200, 4000, 700, 3100, true},
		{"nothing moved is no period", true, [2]int64{500, 900}, 500, 900, 0, 0, false},
		{"counter went backwards after a mihomo restart", true, [2]int64{5000, 9000}, 20, 30, 0, 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			up, down, ok := periodBytes(c.seen, c.last, mihomoProxy{Upload: c.upload, Download: c.download})
			if ok != c.wantPeriod || up != c.wantUp || down != c.wantDown {
				t.Fatalf("periodBytes = (%d, %d, %v), want (%d, %d, %v)", up, down, ok, c.wantUp, c.wantDown, c.wantPeriod)
			}
		})
	}
}

// Reaudit V7: nodes sharing server:port:type but carrying different
// credentials must not collide in the traffic key.
func TestCredentialFingerprintSeparatesNodes(t *testing.T) {
	keyA := proxyKey("example.test", 443, "vless", credentialFingerprint("uuid-a", "", "", "", "", ""))
	keyB := proxyKey("example.test", 443, "vless", credentialFingerprint("uuid-b", "", "", "", "", ""))
	if keyA == keyB {
		t.Fatal("nodes with different credentials must have different traffic keys")
	}
	// Cross-review M2: same password, different username (http/socks5/mieru
	// shape) must also separate.
	userA := credentialFingerprint("", "password", "", "", "user-a", "")
	userB := credentialFingerprint("", "password", "", "", "user-b", "")
	if userA == userB {
		t.Fatal("nodes differing only by username must have different fingerprints")
	}
	if credentialFingerprint("", "", "", "", "", "") != credentialFingerprint("", "", "", "", "", "") {
		t.Fatal("credential-less fingerprint must be stable")
	}
}

// Cross-review M2: stock mihomo emits no credential fields, so a
// credential-less proxy must still attribute when its endpoint is unique —
// and must refuse to guess when it is not.
func TestMatchProxyNode(t *testing.T) {
	exactProxy := mihomoProxy{Server: "exact.example.test", Port: 443, Type: "vmess", UUID: "uuid-a", Password: "password-a"}
	exactID := uuid.New()
	fallbackProxy := mihomoProxy{Server: "fallback.example.test", Port: 8443, Type: "trojan"}
	fallbackID := uuid.New()
	ambiguousProxy := mihomoProxy{Server: "ambiguous.example.test", Port: 443, Type: "vmess"}
	ambiguousFirstID := uuid.New()
	ambiguousSecondID := uuid.New()
	credentialedProxy := mihomoProxy{Server: "credentialed.example.test", Port: 443, Type: "vmess", UUID: "uuid-not-found"}
	credentialedEndpointID := uuid.New()
	missingProxy := mihomoProxy{Server: "missing.example.test", Port: 443, Type: "vmess"}

	tests := []struct {
		name          string
		proxy         mihomoProxy
		nodeMap       map[string]uuid.UUID
		endpointNodes map[string][]uuid.UUID
		wantID        uuid.UUID
		wantMatch     proxyMatch
	}{
		{
			name:  "exact match",
			proxy: exactProxy,
			nodeMap: map[string]uuid.UUID{
				proxyKey(exactProxy.Server, exactProxy.Port, exactProxy.Type, exactProxy.fingerprint()): exactID,
			},
			endpointNodes: map[string][]uuid.UUID{
				endpointKey(exactProxy.Server, exactProxy.Port, exactProxy.Type): {exactID},
			},
			wantID:    exactID,
			wantMatch: matchExact,
		},
		{
			name:    "empty credentials use unique endpoint fallback",
			proxy:   fallbackProxy,
			nodeMap: map[string]uuid.UUID{},
			endpointNodes: map[string][]uuid.UUID{
				endpointKey(fallbackProxy.Server, fallbackProxy.Port, fallbackProxy.Type): {fallbackID},
			},
			wantID:    fallbackID,
			wantMatch: matchEndpointFallback,
		},
		{
			name:    "empty credentials with ambiguous endpoint",
			proxy:   ambiguousProxy,
			nodeMap: map[string]uuid.UUID{},
			endpointNodes: map[string][]uuid.UUID{
				endpointKey(ambiguousProxy.Server, ambiguousProxy.Port, ambiguousProxy.Type): {ambiguousFirstID, ambiguousSecondID},
			},
			wantID:    uuid.Nil,
			wantMatch: matchAmbiguousEndpoint,
		},
		{
			name:    "credentials do not use endpoint fallback",
			proxy:   credentialedProxy,
			nodeMap: map[string]uuid.UUID{},
			endpointNodes: map[string][]uuid.UUID{
				endpointKey(credentialedProxy.Server, credentialedProxy.Port, credentialedProxy.Type): {credentialedEndpointID},
			},
			wantID:    uuid.Nil,
			wantMatch: matchNone,
		},
		{
			name:          "endpoint has no nodes",
			proxy:         missingProxy,
			nodeMap:       map[string]uuid.UUID{},
			endpointNodes: map[string][]uuid.UUID{},
			wantID:        uuid.Nil,
			wantMatch:     matchNone,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotID, gotMatch := matchProxyNode(tt.proxy, tt.nodeMap, tt.endpointNodes)
			if gotID != tt.wantID {
				t.Fatalf("got node ID %s, want %s", gotID, tt.wantID)
			}
			if gotMatch != tt.wantMatch {
				t.Fatalf("got match %d, want %d", gotMatch, tt.wantMatch)
			}
		})
	}
}

// Reaudit R1: a vanished proxy's baseline survives one missing poll, then
// expires instead of lingering as a ghost.
func TestAdvanceBaselinesExpiresAbsentKeys(t *testing.T) {
	r := &Reporter{lastCounters: map[string]counterBaseline{
		"key": {counters: [2]int64{10, 20}},
	}}
	r.advanceBaselines(nil)
	baseline, ok := r.lastCounters["key"]
	if !ok || baseline.absent != 1 || baseline.counters != [2]int64{10, 20} {
		t.Fatalf("baseline after one absent poll = (%+v, %v), want retained", baseline, ok)
	}
	r.advanceBaselines(nil)
	if _, ok := r.lastCounters["key"]; ok {
		t.Fatal("baseline must be cleared after two consecutive absent polls")
	}

	// A seen proxy refreshes and resets its absence count.
	r.lastCounters["key"] = counterBaseline{counters: [2]int64{10, 20}, absent: 1}
	r.advanceBaselines(map[string][2]int64{"key": {30, 40}})
	baseline, ok = r.lastCounters["key"]
	if !ok || baseline.absent != 0 || baseline.counters != [2]int64{30, 40} {
		t.Fatalf("baseline after sighting = (%+v, %v), want refreshed", baseline, ok)
	}
}

// A matched proxy whose node has no source row this poll keeps its old
// baseline, so the pending bytes are re-derived (not lost) once a source
// mapping exists again.
func TestUnattributedDeltaKeepsBaselineForNextPoll(t *testing.T) {
	key := "proxy"
	r := &Reporter{lastCounters: map[string]counterBaseline{
		key: {counters: [2]int64{100, 200}},
	}}
	next := map[string][2]int64{key: {150, 260}}
	restoreUnattributedBaselines(next, r.lastCounters, map[string]struct{}{key: {}})
	r.advanceBaselines(next)
	if got := r.lastCounters[key].counters; got != [2]int64{100, 200} {
		t.Fatalf("baseline advanced without a source: got %v", got)
	}

	up, down, ok := periodBytes(true, r.lastCounters[key].counters, mihomoProxy{Upload: 150, Download: 260})
	if !ok || up != 50 || down != 60 {
		t.Fatalf("restored-source period = (%d, %d, %v), want (50, 60, true)", up, down, ok)
	}
}

// An empty 200 from mihomo while baselines exist is an unavailable sample:
// the stats snapshot and baselines must survive it untouched.
func TestEmptyProxySampleKeepsBaselineAndStats(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"proxies":{}}`))
	}))
	defer srv.Close()

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.SourceTrafficStat{}); err != nil {
		t.Fatal(err)
	}
	seeded := model.SourceTrafficStat{SourceID: uuid.New(), Upload: 10, Download: 20}
	if err := db.Create(&seeded).Error; err != nil {
		t.Fatal(err)
	}

	r := New(srv.URL, "", db)
	r.lastCounters["proxy"] = counterBaseline{counters: [2]int64{100, 200}}
	r.fetchAndStore(context.Background())

	var stats []model.SourceTrafficStat
	if err := db.Find(&stats).Error; err != nil {
		t.Fatal(err)
	}
	if len(stats) != 1 || stats[0].Upload != 10 || stats[0].Download != 20 {
		t.Fatalf("stats after empty sample = %+v, want seeded row kept", stats)
	}
	if got := r.lastCounters["proxy"]; got.counters != [2]int64{100, 200} || got.absent != 0 {
		t.Fatalf("baseline after empty sample = %+v, want untouched", got)
	}
}

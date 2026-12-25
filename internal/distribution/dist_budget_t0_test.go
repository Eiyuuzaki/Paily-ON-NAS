package distribution

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	strs "strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
	node "github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
	"github.com/google/uuid"
	"gopkg.in/yaml.v3"
)

func cfWorkerCacheEntry(t *testing.T, name, server, sni string, score float64, trustTier string) *cache.NodeCacheEntry {
	t.Helper()
	raw := map[string]any{
		"name": name, "type": "vless", "server": server, "port": 443,
		"uuid": uuid.NewString(), "tls": true, "servername": sni,
	}
	n, err := node.New(raw)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(n.ClashMap())
	if err != nil {
		t.Fatal(err)
	}
	return &cache.NodeCacheEntry{
		Server: server, Protocol: "vless", Region: "HK", Score: score,
		ProxyNode: n, Raw: string(b), WorkerEntry: true, Origin: "self-built",
		EffLatencyMs: 40, TrustTier: trustTier,
	}
}

func clashProxiesFromBody(t *testing.T, body []byte) []map[string]any {
	t.Helper()
	var doc struct {
		Proxies []map[string]any `yaml:"proxies"`
	}
	if err := yaml.Unmarshal(body, &doc); err != nil {
		t.Fatalf("unmarshal clash YAML: %v\n%s", err, body)
	}
	return doc.Proxies
}

func TestDistributeExcludesT0MainAndPortVariant(t *testing.T) {
	sni := "dcf1.example.workers.dev"
	t0 := cfWorkerCacheEntry(t, "CF-T0", "104.16.30.1", sni, 0.99, "T0")
	normal := cfWorkerCacheEntry(t, "CF-Public", "104.16.30.2", sni, 0.95, "public")
	h, _ := newDistributionE2EHandler(t, []*cache.NodeCacheEntry{t0, normal})
	h.cfgValues["dist_cf_port_variants"] = "8443"

	w := distributeE2ERequest(h, "clash")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	proxies := clashProxiesFromBody(t, w.Body.Bytes())
	byServer := make(map[string]int)
	for _, p := range proxies {
		byServer[fmt.Sprint(p["server"])]++
	}
	if byServer["104.16.30.1"] != 0 {
		t.Fatalf("T0 node appeared as main or variant: %+v", proxies)
	}
	if byServer["104.16.30.2"] != 2 {
		t.Fatalf("non-T0 Worker should emit main and one 8443 variant: %+v", proxies)
	}
}

func TestDistributeMaxNodesCapsFinalRenderedEntries(t *testing.T) {
	makeEntries := func(n int) []*cache.NodeCacheEntry {
		out := make([]*cache.NodeCacheEntry, 0, n)
		for i := 0; i < n; i++ {
			out = append(out, cfWorkerCacheEntry(t,
				fmt.Sprintf("CF-HK-%d", i+1), fmt.Sprintf("104.16.31.%d", i+1),
				fmt.Sprintf("worker%d.example.com", i+1), 0.95, "public"))
		}
		return out
	}

	t.Run("variants count toward cap in clash", func(t *testing.T) {
		h, _ := newDistributionE2EHandler(t, makeEntries(4))
		h.cfgValues["dist_max_nodes"] = "3"
		h.cfgValues["dist_cf_port_variants"] = "8443"
		w := distributeE2ERequest(h, "clash")
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
		}
		proxies := clashProxiesFromBody(t, w.Body.Bytes())
		if len(proxies) != 3 {
			t.Fatalf("final EntryCount = %d, want 3: %+v", len(proxies), proxies)
		}
	})

	t.Run("variants count toward cap in deferred links", func(t *testing.T) {
		h, _ := newDistributionE2EHandler(t, makeEntries(4))
		h.cfgValues["dist_max_nodes"] = "3"
		h.cfgValues["dist_cf_port_variants"] = "8443"
		w := distributeE2ERequest(h, "links")
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
		}
		lines := strs.Split(strs.TrimSpace(w.Body.String()), "\n")
		if len(lines) != 3 || lines[0] == "" {
			t.Fatalf("links output count = %d, want 3: %q", len(lines), w.Body.String())
		}
	})

	t.Run("WARP shares the budget and is skipped when full", func(t *testing.T) {
		h, _ := newDistributionE2EHandler(t, makeEntries(2))
		enableBudgetTestWARP(t, h)
		h.cfgValues["dist_max_nodes"] = "5"
		h.cfgValues["dist_cf_port_variants"] = "8443"
		w := distributeE2ERequest(h, "clash")
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
		}
		proxies := clashProxiesFromBody(t, w.Body.Bytes())
		warpCount := 0
		for _, p := range proxies {
			if p["name"] == "WARP" {
				warpCount++
			}
		}
		if len(proxies) != 5 || warpCount != 1 {
			t.Fatalf("want 5 entries including 1 WARP, got %d (warp=%d): %+v", len(proxies), warpCount, proxies)
		}

		// A budget already spent by mains and variants leaves no slot for WARP.
		h2, _ := newDistributionE2EHandler(t, makeEntries(2))
		enableBudgetTestWARP(t, h2)
		h2.cfgValues["dist_max_nodes"] = "4"
		h2.cfgValues["dist_cf_port_variants"] = "8443"
		w2 := distributeE2ERequest(h2, "clash")
		if w2.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", w2.Code, w2.Body.String())
		}
		proxies2 := clashProxiesFromBody(t, w2.Body.Bytes())
		for _, p := range proxies2 {
			if p["name"] == "WARP" {
				t.Fatalf("WARP pushed after budget exhausted: %+v", proxies2)
			}
		}
		if len(proxies2) != 4 {
			t.Fatalf("entries = %d, want 4", len(proxies2))
		}
	})

	t.Run("max zero is unlimited and does not suppress WARP", func(t *testing.T) {
		h, _ := newDistributionE2EHandler(t, makeEntries(2))
		enableBudgetTestWARP(t, h)
		h.cfgValues["dist_max_nodes"] = "0"
		h.cfgValues["dist_cf_port_variants"] = "8443"
		w := distributeE2ERequest(h, "clash")
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
		}
		proxies := clashProxiesFromBody(t, w.Body.Bytes())
		if len(proxies) != 5 {
			t.Fatalf("unlimited subscription = %d entries, want 5 (2 mains + 2 variants + WARP)", len(proxies))
		}
	})
}

func enableBudgetTestWARP(t *testing.T, h *Handler) {
	t.Helper()
	resetWARPValidationCache()
	t.Cleanup(resetWARPValidationCache)
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x42}, 32))
	cfg := warpConfig{
		Server: "162.159.198.1", Port: 443, PrivateKey: key, PublicKey: key,
		IP: "100.64.0.2/32", Network: "h3", MTU: 1280, Name: "WARP",
	}
	warpJSON, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	h.cfgValues["warp_enabled"] = "1"
	h.cfgValues["warp_config"] = string(warpJSON)

	seed := cfg
	seed.Name = ""
	seed.Region = ""
	encoded, err := json.Marshal(seed)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(encoded)
	warpValidationCache.Lock()
	if warpValidationCache.entries == nil {
		warpValidationCache.entries = make(map[[sha256.Size]byte]bool)
	}
	warpValidationCache.entries[hash] = true
	warpValidationCache.Unlock()
	if loadWARPNode(h.cfgValues) == nil {
		t.Fatal("seeded WARP node did not load")
	}
}

func TestEntryBudgetCountsRelaysBeforeVariantsAndWARP(t *testing.T) {
	// Counterless generator: relays, mains, variants and WARP all use pushes.
	b := &entryBudget{max: 4}
	for i := 0; i < 2 && b.left(); i++ {
		b.pushed() // relays
	}
	if b.used() != 2 || !b.left() {
		t.Fatalf("after 2 relays used=%d left=%v, want 2/true", b.used(), b.left())
	}
	b.pushed() // main 1
	b.pushed() // variant 1
	if b.left() {
		t.Fatalf("relay + main + variant should exhaust max=4: used=%d", b.used())
	}

	// max <= 0 stays unlimited even after many pushes.
	unlimited := &entryBudget{max: 0}
	for i := 0; i < 20; i++ {
		unlimited.pushed()
	}
	if !unlimited.left() {
		t.Fatal("max=0 must mean unlimited")
	}
}

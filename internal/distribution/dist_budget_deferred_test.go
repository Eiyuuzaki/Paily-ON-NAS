package distribution

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	strs "strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/format"
	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/format/links"
	node "github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
	"github.com/google/uuid"
)

func deferredBudgetEntry(t *testing.T, name, server string, score float64, extra map[string]any) *cache.NodeCacheEntry {
	t.Helper()
	raw := map[string]any{
		"name": name, "type": "vless", "server": server, "port": 443,
		"uuid": uuid.New().String(), "tls": true,
	}
	for k, v := range extra {
		raw[k] = v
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
		Server: server, Protocol: n.Type(), Region: "HK", Score: score,
		ProxyNode: n, Raw: string(b), EffLatencyMs: 40, TrustTier: "public",
	}
}

func decodeSubscriptionLinks(t *testing.T, formatName string, body []byte) []string {
	t.Helper()
	plain := body
	if formatName == "base64" {
		decoded, err := base64.StdEncoding.DecodeString(strs.TrimSpace(string(body)))
		if err != nil {
			t.Fatalf("decode base64 body: %v (%q)", err, body)
		}
		plain = decoded
	}
	if len(plain) == 0 {
		return nil
	}
	return strs.Split(strs.TrimSpace(string(plain)), "\n")
}

func TestDeferredLinkBudgetIgnoresUnencodableProtocols(t *testing.T) {
	extraByProto := map[string]map[string]any{
		"masque": {"type": "masque", "tls": true},
		"snell":  {"type": "snell", "tls": true},
		"naive":  {"type": "naive"},
	}
	for _, formatName := range []string{"links", "base64"} {
		t.Run(formatName, func(t *testing.T) {
			var entries []*cache.NodeCacheEntry
			i := 1
			for proto, extra := range extraByProto {
				for j := 0; j < 2; j++ {
					entries = append(entries, deferredBudgetEntry(t,
						fmt.Sprintf("%s-%d", proto, j), fmt.Sprintf("93.184.216.%d", i), 0.99, extra))
					i++
				}
			}
			// Higher-scored unencodable entries would fill a pre-trimmed selection;
			// budget must only be spent by links the generator can actually emit.
			for j := 0; j < 3; j++ {
				entries = append(entries, deferredBudgetEntry(t,
					fmt.Sprintf("vless-%d", j), fmt.Sprintf("93.184.216.%d", i), 0.85, nil))
				i++
			}
			h, fake := newDistributionE2EHandler(t, entries)
			h.cfgValues["dist_max_nodes"] = "2"

			w := distributeE2ERequest(h, formatName)
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
			}
			lines := decodeSubscriptionLinks(t, formatName, w.Body.Bytes())
			if len(lines) != 2 {
				t.Fatalf("emitted links = %d, want 2 (cap): %q", len(lines), lines)
			}
			for _, line := range lines {
				if !strs.HasPrefix(line, "vless://") {
					t.Fatalf("unexpected non-vless link emitted: %q", line)
				}
			}
			if len(fake.served) != 2 {
				t.Fatalf("served set = %d, want 2 emitted nodes", len(fake.served))
			}
		})
	}
}

func TestDeferredAllUnencodableSelectionReturnsErrorNotEmpty200(t *testing.T) {
	entries := []*cache.NodeCacheEntry{
		deferredBudgetEntry(t, "masque-only", "93.184.216.31", 0.99, map[string]any{"type": "masque", "tls": true}),
		deferredBudgetEntry(t, "snell-only", "93.184.216.32", 0.98, map[string]any{"type": "snell", "tls": true}),
		deferredBudgetEntry(t, "naive-only", "93.184.216.33", 0.97, map[string]any{"type": "naive"}),
	}
	for _, formatName := range []string{"links", "base64"} {
		t.Run(formatName, func(t *testing.T) {
			h, fake := newDistributionE2EHandler(t, entries)
			w := distributeE2ERequest(h, formatName)
			if w.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, body = %s; want 500", w.Code, w.Body.String())
			}
			if w.Body.Len() == 0 {
				t.Fatal("error response must carry a non-empty body, not a blank page")
			}
			if len(fake.served) != 0 {
				t.Fatalf("failed render published served set: %v", fake.served)
			}
		})
	}
}

func TestDeferredEmptyPoolStillAllowsEmptySubscription(t *testing.T) {
	for _, formatName := range []string{"links", "base64"} {
		t.Run(formatName, func(t *testing.T) {
			h, _ := newDistributionE2EHandler(t, nil)
			w := distributeE2ERequest(h, formatName)
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s; want 200 for genuine empty pool", w.Code, w.Body.String())
			}
			if len(decodeSubscriptionLinks(t, formatName, w.Body.Bytes())) != 0 {
				t.Fatalf("empty pool produced links: %q", w.Body.String())
			}
		})
	}
}

func TestSingboxBudgetCountsAcceptedOutbounds(t *testing.T) {
	fixtureAuth := uuid.NewString()
	entries := []*cache.NodeCacheEntry{
		deferredBudgetEntry(t, "ssr-1", "93.184.216.41", 0.95, map[string]any{"type": "ssr", "cipher": "aes-128-gcm", "password": fixtureAuth}),
		deferredBudgetEntry(t, "vless-1", "93.184.216.43", 0.90, nil),
		deferredBudgetEntry(t, "vless-2", "93.184.216.44", 0.89, nil),
		deferredBudgetEntry(t, "vless-3", "93.184.216.45", 0.88, nil),
		deferredBudgetEntry(t, "vless-4", "93.184.216.46", 0.50, nil),
	}
	h, fake := newDistributionE2EHandler(t, entries)
	h.cfgValues["dist_max_nodes"] = "4"

	w := distributeE2ERequest(h, "singbox")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	var doc struct {
		Outbounds []map[string]any `json:"outbounds"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
		t.Fatalf("unmarshal singbox JSON: %v", err)
	}
	if len(doc.Outbounds) == 0 || len(doc.Outbounds) > 4 {
		t.Fatalf("singbox outbounds = %d, want 1..4: %s", len(doc.Outbounds), w.Body.String())
	}
	for _, ob := range doc.Outbounds {
		if ob["type"] != "vless" {
			t.Fatalf("unexpected singbox outbound accepted: %v", ob["type"])
		}
	}
	if len(fake.served) == 0 || len(fake.served) > 4 {
		t.Fatalf("singbox served set = %d, want 1..4", len(fake.served))
	}
}

func TestClashFallbackBudgetCapsProxyLeaves(t *testing.T) {
	for _, capVal := range []string{"2", "4"} {
		t.Run(capVal, func(t *testing.T) {
			entries := make([]*cache.NodeCacheEntry, 0, 4)
			for i := 0; i < 4; i++ {
				e := deferredBudgetEntry(t, fmt.Sprintf("prisma-%d", i), fmt.Sprintf("93.184.216.%d", 50+i), 0.95, nil)
				e.SponsorText = "Prisma"
				entries = append(entries, e)
			}
			h, _ := newDistributionE2EHandler(t, entries)
			h.cfgValues["dist_max_nodes"] = capVal

			w := distributeE2ERequest(h, "clash")
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
			}
			proxies := clashProxiesFromBody(t, w.Body.Bytes())
			want := 4
			if capVal == "2" {
				want = 2
			}
			if len(proxies) != want {
				t.Fatalf("clash proxy leaves = %d, want %d (dist_max_nodes=%s)", len(proxies), want, capVal)
			}
		})
	}
}

func TestLinkEncodableMatchesLinksAndBase64Generators(t *testing.T) {
	fixtureAuth := uuid.NewString()
	cases := []map[string]any{
		{"name": "ok-vless", "type": "vless", "server": "node-a.example.com", "port": 443, "uuid": uuid.New().String(), "tls": true},
		{"name": "ok-vmess", "type": "vmess", "server": "192.0.2.71", "port": 443, "uuid": uuid.New().String(), "tls": true},
		{"name": "ok-hy2", "type": "hysteria2", "server": "192.0.2.72", "port": 443, "password": fixtureAuth},
		{"name": "ok-ss", "type": "ss", "server": "192.0.2.73", "port": 443, "cipher": "aes-128-gcm", "password": fixtureAuth},
		{"name": "masque", "type": "masque", "server": "192.0.2.74", "port": 443},
		{"name": "snell", "type": "snell", "server": "192.0.2.75", "port": 443},
		{"name": "ssh", "type": "ssh", "server": "192.0.2.76", "port": 22},
		{"name": "trusttunnel", "type": "trusttunnel", "server": "192.0.2.77", "port": 443},
		{"name": "naive", "type": "naive", "server": "192.0.2.78", "port": 443},
		{"name": "vless-no-uuid", "type": "vless", "server": "192.0.2.79", "port": 443, "tls": true},
		{"name": "vless-bad-flow", "type": "vless", "server": "192.0.2.80", "port": 443, "uuid": uuid.New().String(), "flow": "xtls-rprx-direct"},
		{"name": "vless-bad-network", "type": "vless", "server": "192.0.2.81", "port": 443, "uuid": uuid.New().String(), "network": "unknown-net"},
		{"name": "vless-reality-no-pbk", "type": "vless", "server": "192.0.2.82", "port": 443, "uuid": uuid.New().String(), "tls": true, "reality-opts": map[string]any{"short-id": "abcd"}},
		{"name": "tuic-bad-uuid", "type": "tuic", "server": "192.0.2.83", "port": 443, "uuid": "not-a-uuid", "password": fixtureAuth},
		{"name": "hy2-no-pass", "type": "hysteria2", "server": "192.0.2.84", "port": 443},
		{"name": "socks5-tls", "type": "socks5", "server": "192.0.2.85", "port": 1080, "tls": true},
		{"name": "ss-bad-plugin", "type": "ss", "server": "192.0.2.86", "port": 443, "cipher": "aes-128-gcm", "password": fixtureAuth, "plugin": "unknown-plugin"},
	}
	cfgs := []format.FormatConfig{
		format.FormatConfig(`{"default":"v2rayn"}`),
		format.FormatConfig(`{"default":"subconverter"}`),
	}
	for _, cfg := range cfgs {
		for _, raw := range cases {
			n, err := node.New(raw)
			if err != nil {
				t.Fatal(err)
			}
			lg := &links.Generator{}
			lg.Push(n, raw["name"].(string))
			_, err = lg.Generate(cfg)
			want := err == nil && lg.EntryCount() == 1
			if got := linkEncodable(n, raw["name"].(string), cfg); got != want {
				t.Errorf("cfg %s node %v: linkEncodable=%v, links generator emitted=%v", cfg, raw["type"], got, want)
			}
			bf, ok := format.Get("base64")
			if !ok {
				t.Fatal("base64 format not registered")
			}
			bg := bf.NewGenerator()
			bg.Push(n, raw["name"].(string))
			bout, berr := bg.Generate(cfg)
			if gotBase64 := berr == nil && len(bout) > 0; gotBase64 != want {
				t.Errorf("cfg %s node %v: base64 emitted=%v, links emitted=%v", cfg, raw["type"], gotBase64, want)
			}
		}
	}
}

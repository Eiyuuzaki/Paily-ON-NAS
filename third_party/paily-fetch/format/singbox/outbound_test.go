package singbox

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/internal/format"
	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
)

func outboundFixture(kind string) map[string]any {
	return map[string]any{
		"name": "fixture", "type": kind, "server": "example.com", "port": 443,
		"uuid": "01234567-89ab-cdef-0123-456789abcdef", "password": "fixture",
		"cipher": "aes-128-gcm", "up": "10 Mbps", "down": "20mbps",
	}
}

func pushOutboundFixture(t *testing.T, raw map[string]any) *Generator {
	t.Helper()
	n, err := node.New(raw)
	if err != nil {
		t.Fatal(err)
	}
	g := (&Factory{}).NewGenerator().(*Generator)
	g.Push(n, "")
	return g
}

func TestOutboundRequiredFields(t *testing.T) {
	for _, tc := range []struct {
		kind, sbType string
		required     []string
	}{
		{"vmess", "vmess", []string{"uuid"}},
		{"vless", "vless", []string{"uuid"}},
		{"trojan", "trojan", []string{"password"}},
		{"ss", "shadowsocks", []string{"cipher", "password"}},
		{"hysteria", "hysteria", []string{"up", "down"}},
		{"hysteria2", "hysteria2", []string{"password"}},
		{"tuic", "tuic", []string{"uuid", "password"}},
		{"socks5", "socks", nil},
		{"http", "http", nil},
		{"anytls", "anytls", []string{"password"}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			raw := outboundFixture(tc.kind)
			g := pushOutboundFixture(t, raw)
			if g.EntryCount() != 1 {
				t.Fatalf("valid node: EntryCount() = %d", g.EntryCount())
			}
			ob := g.items[0]
			if ob["type"] != tc.sbType || ob["server_port"] != 443 || ob["server"] != "example.com" {
				t.Fatalf("unexpected outbound: %#v", ob)
			}
			for _, key := range []string{"uuid", "method"} {
				source := key
				if key == "method" {
					source = "cipher"
				}
				if value, ok := ob[key]; ok && value != raw[source] {
					t.Fatalf("%s = %v; want %v", key, value, raw[source])
				}
			}
			for _, key := range append([]string{"server", "port"}, tc.required...) {
				t.Run("missing-"+key, func(t *testing.T) {
					bad := outboundFixture(tc.kind)
					delete(bad, key)
					if got := pushOutboundFixture(t, bad).EntryCount(); got != 0 {
						t.Fatalf("missing %s: EntryCount() = %d", key, got)
					}
				})
			}
			for _, extra := range []map[string]any{
				{"port": -1}, {"port": 65536}, {"port": 443.5}, {"port": "bad"},
			} {
				bad := outboundFixture(tc.kind)
				for key, value := range extra {
					bad[key] = value
				}
				if got := pushOutboundFixture(t, bad).EntryCount(); got != 0 {
					t.Fatalf("invalid fields %#v: EntryCount() = %d", extra, got)
				}
			}
			wantFingerprint := 1
			switch tc.kind {
			case "vmess", "vless", "trojan", "hysteria", "hysteria2", "tuic", "http", "anytls":
				wantFingerprint = 0
			}
			bad := outboundFixture(tc.kind)
			bad["fingerprint"] = "deadbeef"
			if got := pushOutboundFixture(t, bad).EntryCount(); got != wantFingerprint {
				t.Fatalf("invalid fingerprint: EntryCount() = %d; want %d", got, wantFingerprint)
			}
		})
	}
}

func TestOutboundValidation(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		extra      map[string]any
		want       int
	}{
		{"vmess-uuid", "vmess", map[string]any{"uuid": "bad"}, 0},
		{"vless-uuid", "vless", map[string]any{"uuid": "g1234567-89ab-cdef-0123-456789abcdef"}, 0},
		{"tuic-uuid", "tuic", map[string]any{"uuid": "01234567_89ab-cdef-0123-456789abcdef"}, 0},
		{"uppercase-uuid", "vmess", map[string]any{"uuid": "01234567-89AB-CDEF-0123-456789ABCDEF"}, 1},
		{"ss-cipher", "ss", map[string]any{"cipher": "unsupported"}, 0},
		{"ss-none", "ss", map[string]any{"cipher": "none", "password": ""}, 1},
		{"hysteria-up", "hysteria", map[string]any{"up": "0 Mbps"}, 0},
		{"hysteria-down", "hysteria", map[string]any{"down": "invalid"}, 0},
		{"vless-flow", "vless", map[string]any{"flow": "unsupported"}, 0},
		{"vision-ws", "vless", map[string]any{"flow": "xtls-rprx-vision", "network": "ws"}, 0},
		{"vision-tcp", "vless", map[string]any{"flow": "xtls-rprx-vision", "network": "tcp", "tls": true}, 1},
		{"ss-plugin", "ss", map[string]any{"plugin": "unknown-plugin"}, 0},
		{"obfs-mode", "ss", map[string]any{"plugin": "obfs", "plugin-opts": map[string]any{"mode": "unknown"}}, 0},
		{"obfs-empty-mode", "ss", map[string]any{"plugin": "obfs-local", "plugin-opts": map[string]any{"mode": ""}}, 0},
		{"v2ray-mode", "ss", map[string]any{"plugin": "v2ray-plugin", "plugin-opts": map[string]any{"mode": "unknown"}}, 0},
		{"http-network", "http", map[string]any{"network": "xhttp"}, 0},
		{"http-quic", "http", map[string]any{"network": "quic", "tls": true}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := outboundFixture(tc.kind)
			for key, value := range tc.extra {
				raw[key] = value
			}
			g := pushOutboundFixture(t, raw)
			if g.EntryCount() != tc.want {
				t.Fatalf("EntryCount() = %d; want %d", g.EntryCount(), tc.want)
			}
		})
	}
}

func TestRealityValidation(t *testing.T) {
	for _, kind := range []string{"vmess", "vless", "trojan", "hysteria", "hysteria2", "tuic", "http", "anytls"} {
		for _, tc := range []struct {
			name string
			opts any
			want int
		}{
			{"null", nil, 1},
			{"empty", map[string]any{}, 1},
			{"missing-key", map[string]any{"short-id": "0123"}, 0},
			{"valid", map[string]any{"public-key": "fixture"}, 1},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				raw := outboundFixture(kind)
				raw["reality-opts"] = tc.opts
				g := pushOutboundFixture(t, raw)
				if g.EntryCount() != tc.want {
					t.Fatalf("EntryCount() = %d; want %d", g.EntryCount(), tc.want)
				}
				if tc.name == "empty" {
					tls := clashMap(g.items[0], "tls")
					if _, exists := tls["reality"]; exists {
						t.Fatalf("empty reality-opts must not enable Reality: %#v", tls)
					}
				}
				if tc.name == "valid" {
					tls := clashMap(g.items[0], "tls")
					if tls["enabled"] != true || clashStr(clashMap(tls, "utls"), "fingerprint") != "chrome" {
						t.Fatalf("Reality requires TLS and uTLS: %#v", tls)
					}
				}
			})
		}
	}
}

func TestOutboundTransports(t *testing.T) {
	for _, kind := range []string{"vmess", "vless", "trojan"} {
		for _, tc := range []struct {
			network  string
			tls      bool
			wantType string
		}{
			// The fixture always carries http-opts, so ""/tcp now yield the
			// HTTP transport instead of silently dropping to plain TCP.
			{"", false, "http"}, {"tcp", false, "http"}, {"xhttp", true, "skip"}, {"kcp", true, "skip"},
			{"http", false, "http"}, {"httpupgrade", false, "httpupgrade"}, {"h2", false, "http"},
			{"ws", false, "ws"}, {"grpc", false, "grpc"},
			{"quic", false, "quic"}, {"quic", true, "quic"},
		} {
			t.Run(kind+"/"+tc.network, func(t *testing.T) {
				raw := outboundFixture(kind)
				raw["network"], raw["tls"] = tc.network, tc.tls
				raw["http-opts"] = map[string]any{"method": "GET", "path": []any{"/transport"}, "headers": map[string]any{"Host": []any{"example.com"}, "X-Test": "fixture"}}
				raw["ws-opts"] = map[string]any{"path": "/upgrade", "headers": map[string]any{"Host": "example.com"}}
				g := pushOutboundFixture(t, raw)
				skip := tc.wantType == "skip" || (tc.network == "quic" && !tc.tls && kind != "trojan")
				if skip {
					if g.EntryCount() != 0 {
						t.Fatalf("unsupported transport retained: %#v", g.items)
					}
					return
				}
				if g.EntryCount() != 1 {
					t.Fatalf("supported transport rejected: %s", tc.network)
				}
				trans := clashMap(g.items[0], "transport")
				if tc.wantType == "" {
					if trans != nil {
						t.Fatalf("unexpected transport: %#v", trans)
					}
					return
				}
				if clashStr(trans, "type") != tc.wantType {
					t.Fatalf("transport = %#v; want %s", trans, tc.wantType)
				}
				if tc.network == "http" || tc.network == "tcp" || tc.network == "" {
					hosts := clashStringSlice(trans, "host")
					if len(hosts) != 1 || hosts[0] != "example.com" || trans["path"] != "/transport" || trans["method"] != "GET" || clashMap(trans, "headers")["Host"] != nil {
						t.Fatalf("incorrect HTTP transport: %#v", trans)
					}
				}
				if tc.network == "httpupgrade" && (trans["path"] != "/upgrade" || trans["host"] != "example.com" || trans["headers"] != nil) {
					t.Fatalf("incorrect HTTPUpgrade transport: %#v", trans)
				}
			})
		}
	}
}

func TestSSPluginMapping(t *testing.T) {
	for _, tc := range []struct {
		plugin, want string
	}{
		{"", ""}, {"obfs", "obfs-local"}, {"obfs-local", "obfs-local"}, {"v2ray-plugin", "v2ray-plugin"},
	} {
		t.Run(tc.plugin, func(t *testing.T) {
			raw := outboundFixture("ss")
			raw["plugin"] = tc.plugin
			mode := "http"
			if tc.plugin == "v2ray-plugin" {
				mode = "websocket"
			}
			raw["plugin-opts"] = map[string]any{"mode": mode, "host": "example.com"}
			g := pushOutboundFixture(t, raw)
			if g.EntryCount() != 1 {
				t.Fatalf("supported plugin rejected: %s", tc.plugin)
			}
			if clashStr(g.items[0], "plugin") != tc.want {
				t.Fatalf("plugin = %v; want %s", g.items[0]["plugin"], tc.want)
			}
		})
	}
}

func TestTemplateOutboundReferences(t *testing.T) {
	for _, tc := range []struct {
		name, template, wantError, referrer string
	}{
		{"old-proxy", `{"outbounds":[{"type":"selector","tag":"select","outbounds":["old"]},{"type":"vmess","tag":"old"}]}`, "old", "select"},
		{"selector-default", `{"outbounds":[{"type":"selector","tag":"select","outbounds":["direct"],"default":"old"},{"type":"direct","tag":"direct"}]}`, "old", "select"},
		{"route-final", `{"outbounds":[{"type":"direct","tag":"direct"}],"route":{"final":"missing"}}`, "missing", "route.final"},
		{"route-rule", `{"outbounds":[{"type":"direct","tag":"direct"}],"route":{"rules":[{"outbound":"missing"}]}}`, "missing", "route.rules[0]"},
		{"logical-rule", `{"outbounds":[{"type":"direct","tag":"direct"}],"route":{"rules":[{"type":"logical","rules":[{"outbound":"missing"}]}]}}`, "missing", "route.rules[0].rules[0]"},
		{"empty-selector", `{"outbounds":[{"type":"selector","tag":"select","outbounds":[]}]}`, "empty", "select"},
		{"empty-urltest", `{"outbounds":[{"type":"urltest","tag":"select","outbounds":[]}]}`, "empty", "select"},
		{"valid", `{"outbounds":[{"type":"selector","tag":"select","outbounds":["direct"],"default":"direct"},{"type":"direct","tag":"direct"}],"route":{"final":"select","rules":[{"type":"logical","rules":[{"outbound":"direct"}]}]}}`, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := outboundFixture("trojan")
			if strings.HasPrefix(tc.name, "empty-") {
				raw["server"] = ""
			}
			g := pushOutboundFixture(t, raw)
			cfg, err := json.Marshal(Config{Template: tc.template})
			if err != nil {
				t.Fatal(err)
			}
			data, err := g.Generate(format.FormatConfig(cfg))
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) || !strings.Contains(err.Error(), tc.referrer) || !strings.Contains(err.Error(), "singbox generator:") {
					t.Fatalf("error = %v; want %q referenced by %q", err, tc.wantError, tc.referrer)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var doc map[string]any
			if err := json.Unmarshal(data, &doc); err != nil {
				t.Fatal(err)
			}
			obs := doc["outbounds"].([]any)
			selector := obs[0].(map[string]any)
			refs := clashStringSlice(selector, "outbounds")
			if len(refs) != 2 || refs[0] != "direct" || refs[1] != "fixture" {
				t.Fatalf("selector references = %#v", refs)
			}
		})
	}
}

func TestSBTransportHTTPUpgradeHostHeaderOrder(t *testing.T) {
	transport, ok := sbTransport(map[string]any{
		"network": "ws",
		"ws-opts": map[string]any{
			"v2ray-http-upgrade": true,
			"headers": map[string]any{
				"host": "lower.example",
				"HOST": "upper.example",
			},
		},
	}, false)
	if !ok {
		t.Fatal("sbTransport() returned false")
	}
	if got, want := transport["host"], "upper.example"; got != want {
		t.Fatalf("transport host = %#v, want %q", got, want)
	}
}

func TestSBHTTPTransportHostHeaderOrder(t *testing.T) {
	got, ok := sbHTTPTransport(map[string]any{
		"headers": map[string]any{
			"Host":   []string{"upper.example"},
			"host":   []string{"lower.example"},
			"X-Test": "value",
		},
	})

	if !ok {
		t.Fatal("sbHTTPTransport returned ok=false")
	}

	host, ok := got["host"].([]string)
	if !ok {
		t.Fatalf("got host type %T, want []string", got["host"])
	}
	if len(host) != 1 || host[0] != "upper.example" {
		t.Fatalf("got host %#v, want []string{\"upper.example\"}", host)
	}

	headers, ok := got["headers"].(map[string]any)
	if !ok {
		t.Fatalf("got headers type %T, want map[string]any", got["headers"])
	}

	value, ok := headers["X-Test"].(string)
	if !ok || value != "value" {
		t.Fatalf("got headers[\"X-Test\"] = %#v, want %q", headers["X-Test"], "value")
	}
}

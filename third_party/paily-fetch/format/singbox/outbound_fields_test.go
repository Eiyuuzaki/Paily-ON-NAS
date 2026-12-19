package singbox

import (
	"reflect"
	"testing"
)

func TestOutboundFields(t *testing.T) {
	for _, tc := range []struct {
		name  string
		kind  string
		extra map[string]any
		check func(*testing.T, map[string]any)
		want  int
	}{
		{"vmess-smux", "vmess", map[string]any{"smux": map[string]any{"enabled": true}}, func(t *testing.T, ob map[string]any) {
			if ob["multiplex"] == nil {
				t.Fatal(ob)
			}
		}, 1},
		{"trojan-smux", "trojan", map[string]any{"smux": map[string]any{"enabled": true}}, func(t *testing.T, ob map[string]any) {
			if ob["multiplex"] == nil {
				t.Fatal(ob)
			}
		}, 1},
		{"ss-smux", "ss", map[string]any{"smux": map[string]any{"enabled": true}}, func(t *testing.T, ob map[string]any) {
			if ob["multiplex"] == nil {
				t.Fatal(ob)
			}
		}, 1},
		{"ss-smux-udp-conflict", "ss", map[string]any{"smux": map[string]any{"enabled": true}, "udp-over-tcp": true}, nil, 0},
		{"ss-camellia-128-cfb-reject", "ss", map[string]any{"cipher": "camellia-128-cfb"}, nil, 0},
		{"ss-camellia-192-cfb-reject", "ss", map[string]any{"cipher": "camellia-192-cfb"}, nil, 0},
		{"ss-camellia-256-cfb-reject", "ss", map[string]any{"cipher": "camellia-256-cfb"}, nil, 0},
		{"ss-chacha20-reject", "ss", map[string]any{"cipher": "chacha20"}, nil, 0},
		{"ss-xchacha20-reject", "ss", map[string]any{"cipher": "xchacha20"}, nil, 0},
		{"ss-aes-256-cfb", "ss", map[string]any{"cipher": "aes-256-cfb"}, nil, 1},
		{"ss-chacha20-ietf", "ss", map[string]any{"cipher": "chacha20-ietf"}, nil, 1},
		{"ss-rc4-md5", "ss", map[string]any{"cipher": "rc4-md5"}, nil, 1},
		{"vless-encryption-reject", "vless", map[string]any{"encryption": "mlkem"}, nil, 0},
		{"vless-encryption-none", "vless", map[string]any{"encryption": "none"}, func(t *testing.T, ob map[string]any) {
			if _, ok := ob["encryption"]; ok {
				t.Fatal(ob)
			}
		}, 1},
		{"vless-packet-invalid", "vless", map[string]any{"packet-encoding": "bad"}, nil, 0},
		{"vless-packet-none", "vless", map[string]any{"packet-encoding": "none"}, func(t *testing.T, ob map[string]any) {
			if _, ok := ob["packet_encoding"]; ok {
				t.Fatal(ob)
			}
		}, 1},
		{"vmess-packet", "vmess", map[string]any{"packet-encoding": "xudp"}, func(t *testing.T, ob map[string]any) {
			if ob["packet_encoding"] != "xudp" {
				t.Fatal(ob)
			}
		}, 1},
		{"vmess-cipher-invalid", "vmess", map[string]any{"cipher": "bad"}, nil, 0},
		{"ss-udp-default", "ss", map[string]any{"udp-over-tcp": true}, func(t *testing.T, ob map[string]any) {
			if !reflect.DeepEqual(ob["udp_over_tcp"], map[string]any{"enabled": true, "version": 1}) {
				t.Fatal(ob)
			}
		}, 1},
		{"ss-udp-v2", "ss", map[string]any{"udp-over-tcp": true, "udp-over-tcp-version": 2}, func(t *testing.T, ob map[string]any) {
			if clashMap(ob, "udp_over_tcp")["version"] != 2 {
				t.Fatal(ob)
			}
		}, 1},
		{"ss-udp-false", "ss", map[string]any{"udp": false}, func(t *testing.T, ob map[string]any) {
			if ob["network"] != "tcp" {
				t.Fatal(ob)
			}
		}, 1},
		{"vless-udp-false", "vless", map[string]any{"udp": false}, func(t *testing.T, ob map[string]any) {
			if ob["network"] != "tcp" {
				t.Fatal(ob)
			}
		}, 1},
		{"hy2-hop-int", "hysteria2", map[string]any{"hop-interval": 30}, func(t *testing.T, ob map[string]any) {
			if ob["hop_interval"] != "30s" {
				t.Fatal(ob)
			}
		}, 1},
		{"hy2-hop-string", "hysteria2", map[string]any{"hop-interval": "45s"}, func(t *testing.T, ob map[string]any) {
			if ob["hop_interval"] != "45s" {
				t.Fatal(ob)
			}
		}, 1},
		{"hy2-network-invalid", "hysteria2", map[string]any{"network": "ws"}, nil, 0},
		{"hy2-gecko", "hysteria2", map[string]any{"obfs": "gecko", "obfs-min-packet-size": 100, "obfs-max-packet-size": 200}, func(t *testing.T, ob map[string]any) {
			if clashMap(ob, "obfs")["min_packet_size"] != 100 || clashMap(ob, "obfs")["max_packet_size"] != 200 {
				t.Fatal(ob)
			}
		}, 1},
		{"hy2-obfs-invalid", "hysteria2", map[string]any{"obfs": "bad"}, nil, 0},
		{"tuic-reduce-rtt", "tuic", map[string]any{"reduce-rtt": true, "heartbeat-interval": 250}, func(t *testing.T, ob map[string]any) {
			if ob["zero_rtt_handshake"] != true || ob["heartbeat"] != "250ms" {
				t.Fatal(ob)
			}
		}, 1},
		{"tuic-congestion-invalid", "tuic", map[string]any{"congestion-controller": "bad"}, nil, 0},
		{"tuic-stream", "tuic", map[string]any{"udp-over-stream": true, "udp-relay-mode": "quic"}, func(t *testing.T, ob map[string]any) {
			if ob["udp_over_stream"] != true {
				t.Fatal(ob)
			}
			if _, ok := ob["udp_relay_mode"]; ok {
				t.Fatal(ob)
			}
		}, 1},
		{"http-headers", "http", map[string]any{"headers": map[string]any{"X-Test": []any{"a", "b"}}}, func(t *testing.T, ob map[string]any) {
			if !reflect.DeepEqual(clashMap(ob, "headers")["X-Test"], []string{"a", "b"}) {
				t.Fatal(ob)
			}
		}, 1},
		{"http-header-invalid", "http", map[string]any{"headers": map[string]any{"X-Test": 1}}, nil, 0},
		{"ws-early-explicit", "vmess", map[string]any{"network": "ws", "ws-opts": map[string]any{"max-early-data": 1024}}, func(t *testing.T, ob map[string]any) {
			if clashMap(ob, "transport")["max_early_data"] != 1024 {
				t.Fatal(ob)
			}
		}, 1},
		{"ws-early-path", "vmess", map[string]any{"network": "ws", "ws-opts": map[string]any{"path": "/ws?ed=2048"}}, func(t *testing.T, ob map[string]any) {
			tr := clashMap(ob, "transport")
			if tr["path"] != "/ws" || tr["max_early_data"] != 2048 || tr["early_data_header_name"] != "Sec-WebSocket-Protocol" {
				t.Fatal(tr)
			}
		}, 1},
		{"trojan-disable-sni", "trojan", map[string]any{"disable-sni": true}, func(t *testing.T, ob map[string]any) {
			if clashMap(ob, "tls")["disable_sni"] != true {
				t.Fatal(ob)
			}
		}, 1},
		{"socks-tls", "socks5", map[string]any{"tls": true}, func(t *testing.T, ob map[string]any) {
			if _, exists := ob["tls"]; exists {
				t.Fatal(ob)
			}
		}, 1},
		{"socks-tls-reality", "socks5", map[string]any{"tls": true, "reality-opts": map[string]any{"public-key": "fixture"}}, func(t *testing.T, ob map[string]any) {
			if _, exists := ob["tls"]; exists {
				t.Fatal(ob)
			}
		}, 1},
		{"socks-tls-reality-missing-key", "socks5", map[string]any{"tls": true, "reality-opts": map[string]any{"short-id": "0123"}}, func(t *testing.T, ob map[string]any) {
			if _, exists := ob["tls"]; exists {
				t.Fatal(ob)
			}
		}, 1},
		{"http-tls", "http", map[string]any{"tls": true}, func(t *testing.T, ob map[string]any) {
			if _, exists := ob["tls"]; exists {
				t.Fatal(ob)
			}
		}, 1},
		{"http-tls-reality-missing-key", "http", map[string]any{"tls": true, "reality-opts": map[string]any{"short-id": "0123"}}, func(t *testing.T, ob map[string]any) {
			if _, exists := ob["tls"]; exists {
				t.Fatal(ob)
			}
		}, 1},
		{"anytls-idle", "anytls", map[string]any{"idle-session-check-interval": 10, "idle-session-timeout": "30s", "min-idle-session": 2}, func(t *testing.T, ob map[string]any) {
			if ob["idle_session_check_interval"] != "10s" || ob["idle_session_timeout"] != "30s" || ob["min_idle_session"] != 2 {
				t.Fatal(ob)
			}
		}, 1},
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
			if tc.check != nil && tc.want == 1 {
				tc.check(t, g.items[0])
			}
		})
	}
}

func TestBandwidthParsingAndPluginFallback(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  float64
	}{
		{"10 Mbps", 10}, {"2.5 Mbps", 2.5}, {"2 Gbps", 2000}, {"640 KBps", 5.12}, {"10", 10}, {"abc", 0},
	} {
		if got := parseMbps(tc.input); got != tc.want {
			t.Errorf("parseMbps(%q) = %v; want %v", tc.input, got, tc.want)
		}
	}
	if got := ssPluginOptsString("fallback", map[string]any{"z": true, "a": float64(2), "m": "x"}); got != "a=2;m=x;z=true" {
		t.Fatalf("fallback options = %q", got)
	}
	raw := outboundFixture("hysteria2")
	raw["up"] = "2.5 Mbps"
	g := pushOutboundFixture(t, raw)
	if g.EntryCount() != 1 || g.items[0]["up_mbps"] != 3 {
		t.Fatalf("rounded bandwidth outbound = %#v", g.items)
	}
}

func TestHysteriaAndTransportFieldExtras(t *testing.T) {
	raw := outboundFixture("hysteria")
	raw["hop-interval"] = 30
	if g := pushOutboundFixture(t, raw); g.EntryCount() != 1 || g.items[0]["hop_interval"] != "30s" {
		t.Fatalf("hysteria hop interval = %#v", g.items)
	}
	raw = outboundFixture("vmess")
	raw["network"] = "ws"
	raw["ws-opts"] = map[string]any{"headers": map[string]any{"X-Test": []any{"one"}}}
	g := pushOutboundFixture(t, raw)
	if g.EntryCount() != 1 || !reflect.DeepEqual(clashMap(g.items[0], "transport")["headers"].(map[string]any)["X-Test"], []string{"one"}) {
		t.Fatalf("websocket headers = %#v", g.items)
	}
}

func TestMultiplexAndFingerprintSweep(t *testing.T) {
	for _, tc := range []struct {
		name  string
		kind  string
		extra map[string]any
		check func(*testing.T, map[string]any)
		want  int
	}{
		{"smux-unknown-protocol", "vmess", map[string]any{"smux": map[string]any{"enabled": true, "protocol": "bogus"}}, nil, 0},
		{"smux-brutal-missing-bandwidth", "trojan", map[string]any{"smux": map[string]any{"enabled": true, "brutal-opts": map[string]any{"enabled": true, "up": 10}}}, nil, 0},
		{"smux-brutal-ok", "trojan", map[string]any{"smux": map[string]any{"enabled": true, "protocol": "yamux", "brutal-opts": map[string]any{"enabled": true, "up": 10, "down": 20}}}, func(t *testing.T, ob map[string]any) {
			mux := clashMap(ob, "multiplex")
			if mux["protocol"] != "yamux" || clashMap(mux, "brutal")["down_mbps"] != 20 {
				t.Fatal(ob)
			}
		}, 1},
		{"fingerprint-chrome-psk", "vless", map[string]any{"tls": true, "client-fingerprint": "chrome_psk"}, func(t *testing.T, ob map[string]any) {
			utls := clashMap(clashMap(ob, "tls"), "utls")
			if utls["fingerprint"] != "chrome" {
				t.Fatal(ob)
			}
		}, 1},
		{"fingerprint-unknown-dropped", "vless", map[string]any{"tls": true, "client-fingerprint": "bogus"}, func(t *testing.T, ob map[string]any) {
			if _, ok := clashMap(ob, "tls")["utls"]; ok {
				t.Fatal(ob)
			}
		}, 1},
		{"fingerprint-unknown-reality-chrome", "vless", map[string]any{"client-fingerprint": "bogus", "reality-opts": map[string]any{"public-key": "fixture"}}, func(t *testing.T, ob map[string]any) {
			utls := clashMap(clashMap(ob, "tls"), "utls")
			if utls["fingerprint"] != "chrome" {
				t.Fatal(ob)
			}
		}, 1},
		{"tuic-heartbeat-negative", "tuic", map[string]any{"heartbeat-interval": -5}, nil, 0},
		{"tuic-heartbeat-zero-omitted", "tuic", map[string]any{"heartbeat-interval": 0}, func(t *testing.T, ob map[string]any) {
			if _, ok := ob["heartbeat"]; ok {
				t.Fatal(ob)
			}
		}, 1},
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
			if tc.check != nil && tc.want == 1 {
				tc.check(t, g.items[0])
			}
		})
	}
}

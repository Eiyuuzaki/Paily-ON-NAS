package singbox

import (
	"reflect"
	"testing"
)

func TestSBServerPorts(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		want      []string
	}{
		{"dash", "8443-9000,10000", []string{"8443:9000", "10000"}},
		{"colon", "8443:9000", []string{"8443:9000"}},
		{"single", "10000", []string{"10000"}},
		{"normalize-deduplicate", " 08443-09000, 8443:9000, 010000, 10000 ", []string{"8443:9000", "10000"}},
		{"bounds", "1,65535,1-65535,65535:65535", []string{"1", "65535", "1:65535", "65535:65535"}},
		{"empty", "", nil},
		{"whitespace", " \t ", nil},
		{"non-numeric", "abc", nil},
		{"reversed", "9000-8443", nil},
		{"zero", "0", nil},
		{"too-large", "70000", nil},
		{"empty-entry", "8443,,9000", nil},
		{"leading-comma", ",8443", nil},
		{"trailing-comma", "8443,", nil},
		{"missing-start", "-8443", nil},
		{"missing-end", "8443:", nil},
		{"zero-end", "1:0", nil},
		{"large-end", "1:65536", nil},
		{"mixed-separators", "1-2:3", nil},
		{"signed", "+443", nil},
		{"fractional", "443.5", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := sbServerPorts(tc.raw)
			if ok != (tc.want != nil) || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("sbServerPorts(%q) = %#v, %v; want %#v, %v", tc.raw, got, ok, tc.want, tc.want != nil)
			}
		})
	}
}

func TestOutboundPortHopping(t *testing.T) {
	for _, kind := range []string{"hysteria", "hysteria2"} {
		for _, tc := range []struct {
			name, ports string
			want        []string
			count       int
		}{
			{"dash", "8443-9000,10000", []string{"8443:9000", "10000"}, 1},
			{"single", "10000", []string{"10000"}, 1},
			{"colon", "8443:9000", []string{"8443:9000"}, 1},
			{"normalized", " 08443-09000,8443:9000,010000,10000 ", []string{"8443:9000", "10000"}, 1},
			{"non-numeric", "abc", nil, 1},
			{"reversed", "9000-8443", nil, 1},
			{"zero", "0", nil, 1},
			{"too-large", "70000", nil, 1},
			{"empty-entry", "8443,,9000", nil, 1},
			{"whitespace", " \t ", nil, 1},
			{"absent", "", nil, 1},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				raw := outboundFixture(kind)
				if tc.ports != "" {
					raw["ports"] = tc.ports
				}
				g := pushOutboundFixture(t, raw)
				if g.EntryCount() != tc.count {
					t.Fatalf("EntryCount() = %d; want %d", g.EntryCount(), tc.count)
				}
				if tc.count == 0 {
					return
				}
				ob := g.items[0]
				if _, exists := ob["ports"]; exists {
					t.Fatalf("unexpected ports field: %#v", ob)
				}
				if tc.want == nil {
					if ob["server_port"] != 443 {
						t.Fatalf("server_port = %v; want 443", ob["server_port"])
					}
					if _, exists := ob["server_ports"]; exists {
						t.Fatalf("unexpected server_ports without hopping: %#v", ob)
					}
					return
				}
				if _, exists := ob["server_port"]; exists {
					t.Fatalf("server_port conflicts with server_ports: %#v", ob)
				}
				if !reflect.DeepEqual(ob["server_ports"], tc.want) {
					t.Fatalf("server_ports = %#v; want %#v", ob["server_ports"], tc.want)
				}
			})
		}
	}
}

func TestOutboundGRPCAuthority(t *testing.T) {
	for _, kind := range []string{"vmess", "vless", "trojan"} {
		t.Run(kind, func(t *testing.T) {
			raw := outboundFixture(kind)
			raw["network"], raw["tls"] = "grpc", true
			raw["servername"], raw["sni"] = "example.com", "example.com"
			raw["grpc-opts"] = map[string]any{
				"grpc-service-name": "fixture-service",
				"grpc-authority":    "192.0.2.1",
				"grpc-mode":         "multi",
			}
			g := pushOutboundFixture(t, raw)
			if g.EntryCount() != 1 {
				t.Fatalf("EntryCount() = %d; want 1", g.EntryCount())
			}
			ob := g.items[0]
			trans := clashMap(ob, "transport")
			if trans["type"] != "grpc" || trans["service_name"] != "fixture-service" {
				t.Fatalf("incorrect grpc transport: %#v", trans)
			}
			for _, key := range []string{"authority", "mode"} {
				if _, exists := trans[key]; exists {
					t.Fatalf("unexpected grpc %s field: %#v", key, trans)
				}
			}
			if clashStr(clashMap(ob, "tls"), "server_name") != "example.com" {
				t.Fatalf("TLS server_name changed: %#v", ob["tls"])
			}
		})
	}
}

func TestOutboundRealityTLS(t *testing.T) {
	for _, kind := range []string{"vmess", "vless", "trojan", "hysteria", "hysteria2", "tuic", "http", "anytls"} {
		for _, tc := range []struct {
			name      string
			tls       any
			publicKey string
			count     int
		}{
			{"implicit", nil, "fixture", 1},
			{"explicit-false", false, "fixture", 1},
			{"explicit-true", true, "fixture", 1},
			{"empty-key", nil, "", 0},
			{"empty-key-explicit-false", false, "", 0},
			{"empty-key-explicit-true", true, "", 0},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				if kind == "http" {
					tc.count = 1
				}
				raw := outboundFixture(kind)
				raw["reality-opts"] = map[string]any{"public-key": tc.publicKey}
				if tc.tls != nil {
					raw["tls"] = tc.tls
				}
				g := pushOutboundFixture(t, raw)
				if g.EntryCount() != tc.count {
					t.Fatalf("EntryCount() = %d; want %d", g.EntryCount(), tc.count)
				}
				if tc.count == 0 {
					return
				}
				if kind == "http" {
					if _, exists := g.items[0]["tls"]; exists {
						t.Fatalf("unexpected TLS field: %#v", g.items[0])
					}
					return
				}
				tls := clashMap(g.items[0], "tls")
				reality := clashMap(tls, "reality")
				if tls["enabled"] != true || reality["enabled"] != true || reality["public_key"] != tc.publicKey {
					t.Fatalf("Reality requires TLS and its public key: %#v", tls)
				}
			})
		}
	}
}

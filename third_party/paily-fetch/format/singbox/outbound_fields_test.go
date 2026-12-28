package singbox

import (
	"encoding/base64"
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
		{"anytls-idle-invalid", "anytls", map[string]any{"idle-session-check-interval": "bad", "idle-session-timeout": "bad", "min-idle-session": true}, checkOutboundFields(nil, "idle_session_check_interval", "idle_session_timeout", "min_idle_session"), 1},
		{"anytls-idle-negative", "anytls", map[string]any{"idle-session-check-interval": "-1s", "idle-session-timeout": "-2s", "min-idle-session": -1}, checkOutboundFields(nil, "idle_session_check_interval", "idle_session_timeout", "min_idle_session"), 1},
		{"anytls-min-idle-zero", "anytls", map[string]any{"min-idle-session": 0}, checkOutboundFields(nil, "min_idle_session"), 1},
		{"anytls-idle-null", "anytls", map[string]any{"idle-session-check-interval": nil, "idle-session-timeout": nil, "min-idle-session": nil}, checkOutboundFields(nil, "idle_session_check_interval", "idle_session_timeout", "min_idle_session"), 1},
		{"anytls-min-idle-fraction", "anytls", map[string]any{"min-idle-session": 1.5}, checkOutboundFields(nil, "min_idle_session"), 1},
		{"anytls-duration-numeric-invalid", "anytls", map[string]any{"idle-session-check-interval": -1, "idle-session-timeout": 0.5}, checkOutboundFields(nil, "idle_session_check_interval", "idle_session_timeout"), 1},
		{"hy1-hop-null", "hysteria", map[string]any{"hop-interval": nil}, checkOutboundFields(nil, "hop_interval"), 1},
		{"hy1-hop-invalid", "hysteria", map[string]any{"hop-interval": "bad"}, checkOutboundFields(nil, "hop_interval"), 1},
		{"hy1-hop-negative", "hysteria", map[string]any{"hop-interval": "-1s"}, checkOutboundFields(nil, "hop_interval"), 1},
		{"hy1-ports-invalid", "hysteria", map[string]any{"ports": "100-90"}, checkOutboundFields(map[string]any{"server_port": clashInt(outboundFixture("hysteria"), "port")}, "server_ports"), 1},
		{"hy2-hop-null", "hysteria2", map[string]any{"hop-interval": nil}, checkOutboundFields(nil, "hop_interval"), 1},
		{"hy2-hop-invalid", "hysteria2", map[string]any{"hop-interval": "bad"}, checkOutboundFields(nil, "hop_interval"), 1},
		{"hy2-hop-negative", "hysteria2", map[string]any{"hop-interval": "-1s"}, checkOutboundFields(nil, "hop_interval"), 1},
		{"hy2-ports-invalid", "hysteria2", map[string]any{"ports": "443,bad"}, checkOutboundFields(map[string]any{"server_port": clashInt(outboundFixture("hysteria2"), "port")}, "server_ports"), 1},
		{"tuic-heartbeat-bare", "tuic", map[string]any{"heartbeat-interval": "250"}, checkOutboundFields(map[string]any{"heartbeat": "250ms"}), 1},
		{"tuic-heartbeat-duration", "tuic", map[string]any{"heartbeat-interval": "250ms"}, checkOutboundFields(map[string]any{"heartbeat": "250ms"}), 1},
		{"tuic-heartbeat-null", "tuic", map[string]any{"heartbeat-interval": nil}, checkOutboundFields(nil, "heartbeat"), 1},
		{"tuic-heartbeat-invalid", "tuic", map[string]any{"heartbeat-interval": "bad"}, checkOutboundFields(nil, "heartbeat"), 1},
		{"tuic-heartbeat-negative-string", "tuic", map[string]any{"heartbeat-interval": "-5"}, checkOutboundFields(nil, "heartbeat"), 1},
		{"tuic-heartbeat-negative-duration", "tuic", map[string]any{"heartbeat-interval": "-5ms"}, checkOutboundFields(nil, "heartbeat"), 1},
		{"tuic-heartbeat-zero-string", "tuic", map[string]any{"heartbeat-interval": "0"}, checkOutboundFields(nil, "heartbeat"), 1},
		{"tuic-heartbeat-int64", "tuic", map[string]any{"heartbeat-interval": int64(250)}, checkOutboundFields(map[string]any{"heartbeat": "250ms"}), 1},
		{"tuic-heartbeat-float", "tuic", map[string]any{"heartbeat-interval": float64(250)}, checkOutboundFields(map[string]any{"heartbeat": "250ms"}), 1},
		{"tuic-heartbeat-fraction", "tuic", map[string]any{"heartbeat-interval": 1.5}, checkOutboundFields(nil, "heartbeat"), 1},
		{"tuic-heartbeat-bool", "tuic", map[string]any{"heartbeat-interval": true}, checkOutboundFields(nil, "heartbeat"), 1},
		{"tuic-relay-invalid", "tuic", map[string]any{"udp-relay-mode": "bad"}, checkOutboundFields(nil, "udp_relay_mode"), 1},
		{"ss-udp-null", "ss", map[string]any{"udp-over-tcp": true, "udp-over-tcp-version": nil}, checkOutboundFields(map[string]any{"udp_over_tcp": map[string]any{"enabled": true, "version": 1}}), 1},
		{"ss-udp-v3", "ss", map[string]any{"udp-over-tcp": true, "udp-over-tcp-version": 3}, nil, 0},
		{"ss-udp-invalid", "ss", map[string]any{"udp-over-tcp": true, "udp-over-tcp-version": "bad"}, nil, 0},
		{"ss-udp-fraction", "ss", map[string]any{"udp-over-tcp": true, "udp-over-tcp-version": 1.5}, nil, 0},
		{"ss-plugin-mode-null", "ss", map[string]any{"plugin": "obfs", "plugin-opts": map[string]any{"mode": nil}}, checkOutboundFields(map[string]any{"plugin": "obfs-local", "plugin_opts": ""}), 1},
		{"http-headers-null", "http", map[string]any{"headers": nil}, checkOutboundFields(nil, "headers"), 1},
		{"http-headers-nonmap", "http", map[string]any{"headers": "bad"}, nil, 0}, // malformed headers reject, not silently drop
		{"http-headers-mixed", "http", map[string]any{"headers": map[string]any{"X-Good": []any{"a", "b"}, "X-Scalar": "ok", "X-Bad": []any{"a", 1}, "X-Null": nil}}, checkOutboundFields(map[string]any{"headers": map[string]any{"X-Good": []string{"a", "b"}, "X-Scalar": "ok"}}), 1},
		{"vmess-packet-invalid", "vmess", map[string]any{"packet-encoding": "bad"}, checkOutboundFields(nil, "packet_encoding"), 1},
		{"ss-fingerprint", "ss", map[string]any{"fingerprint": "fixture"}, checkOutboundFields(nil, "tls"), 1},
		{"socks-fingerprint", "socks5", map[string]any{"fingerprint": "fixture"}, checkOutboundFields(nil, "tls"), 1},
		{"http-fingerprint", "http", map[string]any{"fingerprint": "fixture"}, nil, 0},
		{"vless-fingerprint", "vless", map[string]any{"tls": true, "fingerprint": "fixture"}, nil, 0},
		{"vless-empty-reality-no-tls", "vless", map[string]any{"tls": false, "reality-opts": map[string]any{}}, checkOutboundFields(nil, "tls"), 1},
		{"vless-empty-reality-tls", "vless", map[string]any{"tls": true, "reality-opts": map[string]any{}}, func(t *testing.T, ob map[string]any) {
			tls, ok := ob["tls"].(map[string]any)
			if !ok || tls["enabled"] != true {
				t.Fatalf("missing enabled TLS: %#v", ob)
			}
			if _, exists := tls["reality"]; exists {
				t.Fatalf("empty reality-opts emitted Reality: %#v", tls)
			}
		}, 1},
		{"ws-early-null", "vmess", map[string]any{"network": "ws", "ws-opts": map[string]any{"path": "/ws?ed=2048", "max-early-data": nil}}, checkOutboundFields(map[string]any{"transport": map[string]any{"type": "ws", "path": "/ws", "max_early_data": 2048, "early_data_header_name": "Sec-WebSocket-Protocol"}}), 1},
		{"ws-early-negative", "vmess", map[string]any{"network": "ws", "ws-opts": map[string]any{"path": "/ws?ed=2048", "max-early-data": -5}}, checkOutboundFields(map[string]any{"transport": map[string]any{"type": "ws", "path": "/ws", "max_early_data": 2048, "early_data_header_name": "Sec-WebSocket-Protocol"}}), 1},
		{"ws-early-invalid", "vmess", map[string]any{"network": "ws", "ws-opts": map[string]any{"path": "/ws?ed=2048", "max-early-data": "bad"}}, checkOutboundFields(map[string]any{"transport": map[string]any{"type": "ws", "path": "/ws", "max_early_data": 2048, "early_data_header_name": "Sec-WebSocket-Protocol"}}), 1},
		{"ws-early-fraction", "vmess", map[string]any{"network": "ws", "ws-opts": map[string]any{"path": "/ws?ed=2048", "max-early-data": 1.5}}, checkOutboundFields(map[string]any{"transport": map[string]any{"type": "ws", "path": "/ws", "max_early_data": 2048, "early_data_header_name": "Sec-WebSocket-Protocol"}}), 1},
		{"smux-brutal-bandwidth", "trojan", map[string]any{"smux": map[string]any{"enabled": true, "brutal-opts": map[string]any{"enabled": true, "up": "50 Mbps", "down": 0.5}}}, checkOutboundFields(map[string]any{"multiplex": map[string]any{"enabled": true, "protocol": "smux", "brutal": map[string]any{"enabled": true, "up_mbps": 50, "down_mbps": 1}}}), 1},
		{"ws-headers-mixed", "vmess", map[string]any{"network": "ws", "ws-opts": map[string]any{"headers": map[string]any{"X-Good": []any{"a"}, "X-Bad": 1}}}, checkOutboundFields(map[string]any{"transport": map[string]any{"type": "ws", "headers": map[string]any{"X-Good": []string{"a"}}}}), 1},
		{"http-transport-headers-mixed", "vmess", map[string]any{"network": "http", "http-opts": map[string]any{"headers": map[string]any{"Host": []any{"example.com", 1}, "X-Good": []any{"a"}, "X-Bad": 1}}}, checkOutboundFields(map[string]any{"transport": map[string]any{"type": "http", "headers": map[string]any{"X-Good": []string{"a"}}}}), 1},
		{"http-transport-headers-invalid", "vmess", map[string]any{"network": "http", "http-opts": map[string]any{"headers": map[string]any{"Host": 1, "X-Bad": 1}}}, checkOutboundFields(map[string]any{"transport": map[string]any{"type": "http"}}), 1},
		{"ws-headers-invalid", "vmess", map[string]any{"network": "ws", "ws-opts": map[string]any{"headers": map[string]any{"X-Bad": 1}}}, checkOutboundFields(map[string]any{"transport": map[string]any{"type": "ws"}}), 1},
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
		{"ss-xchacha20", "ss", map[string]any{"cipher": "xchacha20"}, checkOutboundFields(map[string]any{"method": "xchacha20"}), 1},
		{"ss-chacha8-ietf-poly1305-reject", "ss", map[string]any{"cipher": "chacha8-ietf-poly1305"}, nil, 0},
		{"ss-aes-128-ccm-reject", "ss", map[string]any{"cipher": "aes-128-ccm"}, nil, 0},
		{"ss-aegis-256-reject", "ss", map[string]any{"cipher": "aegis-256"}, nil, 0},
		{"ss-ascon128a-reject", "ss", map[string]any{"cipher": "ascon128a"}, nil, 0},
		{"ss-2022-blake3-aes-256-ccm-reject", "ss", map[string]any{"cipher": "2022-blake3-aes-256-ccm"}, nil, 0},
		{"ss-aes-256-cfb", "ss", map[string]any{"cipher": "aes-256-cfb"}, nil, 1},
		{"ss-chacha20-ietf", "ss", map[string]any{"cipher": "chacha20-ietf"}, nil, 1},
		{"ss-rc4-md5", "ss", map[string]any{"cipher": "rc4-md5"}, nil, 1},
		{"ss-chacha20-ietf-poly1305", "ss", map[string]any{"cipher": "chacha20-ietf-poly1305"}, checkOutboundFields(map[string]any{"method": "chacha20-ietf-poly1305"}), 1},
		{"ss-2022-blake3-aes-128-gcm", "ss", map[string]any{"cipher": "2022-blake3-aes-128-gcm", "password": base64.StdEncoding.EncodeToString(make([]byte, 16))}, checkOutboundFields(map[string]any{"method": "2022-blake3-aes-128-gcm"}), 1},
		{"vless-encryption-reject", "vless", map[string]any{"encryption": "mlkem"}, nil, 0},
		{"vless-encryption-none", "vless", map[string]any{"encryption": "none"}, func(t *testing.T, ob map[string]any) {
			if _, ok := ob["encryption"]; ok {
				t.Fatal(ob)
			}
		}, 1},
		{"vless-packet-invalid", "vless", map[string]any{"packet-encoding": "bad"}, checkOutboundFields(nil, "packet_encoding"), 1},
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
		{"smux-no-protocol", "vmess", map[string]any{"smux": map[string]any{"enabled": true}}, func(t *testing.T, ob map[string]any) {
			if clashMap(ob, "multiplex")["protocol"] != "smux" {
				t.Fatal(ob)
			}
		}, 1},
		{"vless-vision-no-tls", "vless", map[string]any{"flow": "xtls-rprx-vision"}, nil, 0},
		{"vless-vision-tls", "vless", map[string]any{"flow": "xtls-rprx-vision", "tls": true}, checkOutboundFields(map[string]any{"flow": "xtls-rprx-vision"}), 1},
		{"hy2-network-invalid", "hysteria2", map[string]any{"network": "ws"}, checkOutboundFields(nil, "network"), 1},
		{"hy2-gecko", "hysteria2", map[string]any{"obfs": "gecko", "obfs-password": "CHANGE_ME", "obfs-min-packet-size": 100, "obfs-max-packet-size": 200}, func(t *testing.T, ob map[string]any) {
			if clashMap(ob, "obfs")["min_packet_size"] != 100 || clashMap(ob, "obfs")["max_packet_size"] != 200 || clashMap(ob, "obfs")["password"] != "CHANGE_ME" {
				t.Fatal(ob)
			}
		}, 1},
		{"hy2-obfs-invalid", "hysteria2", map[string]any{"obfs": "bad"}, nil, 0},
		{"hy2-obfs-no-password", "hysteria2", map[string]any{"obfs": "salamander"}, nil, 0},
		{"tuic-reduce-rtt", "tuic", map[string]any{"reduce-rtt": true, "heartbeat-interval": 250}, func(t *testing.T, ob map[string]any) {
			if ob["zero_rtt_handshake"] != true || ob["heartbeat"] != "250ms" {
				t.Fatal(ob)
			}
		}, 1},
		{"tuic-congestion-invalid", "tuic", map[string]any{"congestion-controller": "bad"}, checkOutboundFields(nil, "congestion_control"), 1},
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
		{"http-header-invalid", "http", map[string]any{"headers": map[string]any{"X-Test": 1}}, checkOutboundFields(nil, "headers"), 1},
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
		{"ws-ed-preserves-query-bytes", "vmess", map[string]any{"network": "ws", "ws-opts": map[string]any{"path": "/ws?sig=ab%2Fcd&ed=2048&x=1"}}, func(t *testing.T, ob map[string]any) {
			tr := clashMap(ob, "transport")
			if tr["path"] != "/ws?sig=ab%2Fcd&x=1" || tr["max_early_data"] != 2048 || tr["early_data_header_name"] != "Sec-WebSocket-Protocol" {
				t.Fatal(tr)
			}
		}, 1},
		{"ws-ed-only", "vmess", map[string]any{"network": "ws", "ws-opts": map[string]any{"path": "/ws?ed=2048"}}, func(t *testing.T, ob map[string]any) {
			tr := clashMap(ob, "transport")
			if tr["path"] != "/ws" || tr["max_early_data"] != 2048 || tr["early_data_header_name"] != "Sec-WebSocket-Protocol" {
				t.Fatal(tr)
			}
		}, 1},
		{"ws-ed-nonnumeric-ignored", "vmess", map[string]any{"network": "ws", "ws-opts": map[string]any{"path": "/ws?ed=abc"}}, func(t *testing.T, ob map[string]any) {
			tr := clashMap(ob, "transport")
			if tr["path"] != "/ws" {
				t.Fatal(tr)
			}
			if _, ok := tr["max_early_data"]; ok {
				t.Fatal(tr)
			}
		}, 1},
		{"ws-ed-empty-ignored", "vmess", map[string]any{"network": "ws", "ws-opts": map[string]any{"path": "/ws?ed="}}, func(t *testing.T, ob map[string]any) {
			tr := clashMap(ob, "transport")
			if tr["path"] != "/ws" {
				t.Fatal(tr)
			}
			if _, ok := tr["max_early_data"]; ok {
				t.Fatal(tr)
			}
		}, 1},
		{"ws-ed-zero-ignored", "vmess", map[string]any{"network": "ws", "ws-opts": map[string]any{"path": "/ws?ed=0"}}, func(t *testing.T, ob map[string]any) {
			tr := clashMap(ob, "transport")
			if tr["path"] != "/ws" {
				t.Fatal(tr)
			}
			if _, ok := tr["max_early_data"]; ok {
				t.Fatal(tr)
			}
		}, 1},
		{"ws-ed-negative-ignored", "vmess", map[string]any{"network": "ws", "ws-opts": map[string]any{"path": "/ws?ed=-1"}}, func(t *testing.T, ob map[string]any) {
			tr := clashMap(ob, "transport")
			if tr["path"] != "/ws" {
				t.Fatal(tr)
			}
			if _, ok := tr["max_early_data"]; ok {
				t.Fatal(tr)
			}
		}, 1},
		{"ws-ed-over-int32-ignored", "vmess", map[string]any{"network": "ws", "ws-opts": map[string]any{"path": "/ws?ed=2147483648"}}, func(t *testing.T, ob map[string]any) {
			if _, ok := clashMap(ob, "transport")["max_early_data"]; ok {
				t.Fatal(ob)
			}
		}, 1},
		{"ws-ed-uint32-ignored", "vmess", map[string]any{"network": "ws", "ws-opts": map[string]any{"path": "/ws?ed=4294967295"}}, func(t *testing.T, ob map[string]any) {
			if _, ok := clashMap(ob, "transport")["max_early_data"]; ok {
				t.Fatal(ob)
			}
		}, 1},
		{"ws-max-early-over-int32-ignored", "vmess", map[string]any{"network": "ws", "ws-opts": map[string]any{"path": "/ws?ed=2048", "max-early-data": float64(3000000000)}}, func(t *testing.T, ob map[string]any) {
			if clashMap(ob, "transport")["max_early_data"] != 2048 {
				t.Fatal(ob)
			}
		}, 1},
		{"ws-ed-multiple-ignored", "vmess", map[string]any{"network": "ws", "ws-opts": map[string]any{"path": "/ws?ed=2048&ed=1024"}}, func(t *testing.T, ob map[string]any) {
			tr := clashMap(ob, "transport")
			if tr["path"] != "/ws" {
				t.Fatal(tr)
			}
			if _, ok := tr["max_early_data"]; ok {
				t.Fatal(tr)
			}
		}, 1},
		{"ws-ed-invalid-escape-kept", "vmess", map[string]any{"network": "ws", "ws-opts": map[string]any{"path": "/ws%zz?ed=2048"}}, func(t *testing.T, ob map[string]any) {
			tr := clashMap(ob, "transport")
			if tr["path"] != "/ws%zz?ed=2048" {
				t.Fatal(tr)
			}
			if _, ok := tr["max_early_data"]; ok {
				t.Fatal(tr)
			}
		}, 1},
		{"ws-path-without-ed", "vmess", map[string]any{"network": "ws", "ws-opts": map[string]any{"path": "/ws?x=1"}}, func(t *testing.T, ob map[string]any) {
			tr := clashMap(ob, "transport")
			if tr["path"] != "/ws?x=1" {
				t.Fatal(tr)
			}
		}, 1},
		{"ws-ed-before-fragment", "vmess", map[string]any{"network": "ws", "ws-opts": map[string]any{"path": "/ws?ed=2048#frag"}}, func(t *testing.T, ob map[string]any) {
			tr := clashMap(ob, "transport")
			if tr["path"] != "/ws#frag" || tr["max_early_data"] != 2048 || tr["early_data_header_name"] != "Sec-WebSocket-Protocol" {
				t.Fatal(tr)
			}
		}, 1},
		{"trojan-disable-sni", "trojan", map[string]any{"disable-sni": true}, func(t *testing.T, ob map[string]any) {
			if clashMap(ob, "tls")["disable_sni"] != true {
				t.Fatal(ob)
			}
		}, 1},
		{"socks-tls", "socks5", map[string]any{"tls": true}, nil, 0},
		{"socks-tls-reality", "socks5", map[string]any{"tls": true, "reality-opts": map[string]any{"public-key": "fixture"}}, nil, 0},
		{"socks-tls-reality-missing-key", "socks5", map[string]any{"tls": true, "reality-opts": map[string]any{"short-id": "0123"}}, nil, 0},
		{"http-tls", "http", map[string]any{"tls": true}, func(t *testing.T, ob map[string]any) {
			tls, ok := ob["tls"].(map[string]any)
			if !ok || tls["enabled"] != true {
				t.Fatalf("expected enabled TLS: %#v", ob)
			}
		}, 1},
		{"http-tls-reality-missing-key", "http", map[string]any{"tls": true, "reality-opts": map[string]any{"short-id": "0123"}}, nil, 0},
		{"http-plain", "http", map[string]any{}, func(t *testing.T, ob map[string]any) {
			if _, exists := ob["tls"]; exists {
				t.Fatal(ob)
			}
		}, 1},
		{"socks-reality-only", "socks5", map[string]any{"reality-opts": map[string]any{"public-key": "fixture"}}, nil, 0},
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

func checkOutboundFields(want map[string]any, absent ...string) func(*testing.T, map[string]any) {
	return func(t *testing.T, ob map[string]any) {
		t.Helper()
		for key, value := range want {
			if !reflect.DeepEqual(ob[key], value) {
				t.Errorf("%s = %#v; want %#v", key, ob[key], value)
			}
		}
		for _, key := range absent {
			if _, exists := ob[key]; exists {
				t.Errorf("%s must be absent: %#v", key, ob)
			}
		}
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
		{"tuic-heartbeat-negative", "tuic", map[string]any{"heartbeat-interval": -5}, checkOutboundFields(nil, "heartbeat"), 1},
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

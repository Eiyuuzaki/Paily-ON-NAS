package links

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

func TestR16GroupBTransportRepresentability(t *testing.T) {
	base := map[string]any{"server": "example.com", "port": 443, "uuid": "id"}
	with := func(extra map[string]any) map[string]any {
		m := make(map[string]any, len(base)+len(extra))
		for k, v := range base {
			m[k] = v
		}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	if link, ok := emitVLESS(with(map[string]any{"header-type": "http", "http-opts": map[string]any{"path": "/x", "host": "edge.example"}}), "test"); !ok {
		t.Fatal("empty-network TCP HTTP camouflage was dropped")
	} else {
		q, _ := url.Parse(link)
		if q.Query().Get("headerType") != "http" || q.Query().Get("host") != "edge.example" || q.Query().Get("path") != "/x" {
			t.Fatalf("TCP camouflage params missing: %s", link)
		}
	}
	vmess := with(map[string]any{"network": "grpc", "grpc-opts": map[string]any{"grpc-authority": "edge.example", "grpc-mode": "gun"}})
	link, ok := emitVMess(vmess, "test", "")
	if !ok {
		t.Fatal("gun gRPC VMess dropped")
	}
	data, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(link, "vmess://"))
	var obj map[string]any
	if err := json.Unmarshal(data, &obj); err != nil || obj["host"] != "edge.example" {
		t.Fatalf("gRPC authority not encoded as host: %s (%v)", data, err)
	}
	vmess["grpc-opts"] = map[string]any{"grpc-mode": "multi"}
	if _, ok := emitVMess(vmess, "test", ""); ok {
		t.Fatal("multi gRPC mode was not dropped")
	}
	for _, tc := range []struct {
		name    string
		headers map[string]any
		keep    bool
	}{
		{"non-host", map[string]any{"X-Route": "edge"}, false},
		{"host", map[string]any{"Host": "edge.example"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := with(map[string]any{"network": "ws", "ws-opts": map[string]any{"headers": tc.headers}})
			_, got := emitVLESS(m, "test")
			if got != tc.keep {
				t.Fatalf("VLESS ws kept=%v, want %v", got, tc.keep)
			}
			if tc.name == "non-host" {
				if _, got := emitVMess(m, "test", ""); got {
					t.Fatal("VMess ws with non-Host header was kept")
				}
			}
		})
	}
	for _, method := range []struct {
		value string
		keep  bool
	}{{"POST", false}, {"GET", true}} {
		m := with(map[string]any{"network": "http", "http-opts": map[string]any{"method": method.value}})
		if _, got := emitVLESS(m, "test"); got != method.keep {
			t.Fatalf("HTTP method %s kept=%v, want %v", method.value, got, method.keep)
		}
		if _, got := emitVMess(m, "test", ""); got != method.keep {
			t.Fatalf("VMess HTTP method %s kept=%v, want %v", method.value, got, method.keep)
		}
	}
	for _, tc := range []struct {
		name    string
		network string
		opts    map[string]any
		keep    bool
	}{
		{"http-non-host", "http", map[string]any{"headers": map[string]any{"Host": "edge.example", "X-Route": "edge"}}, false},
		{"http-host", "http", map[string]any{"headers": map[string]any{"Host": "edge.example"}}, true},
		{"tcp-non-host", "", map[string]any{"headers": map[string]any{"X-Route": "edge"}}, false},
		{"tcp-post-implied", "", map[string]any{"method": "POST"}, false},
		{"tcp-get", "", map[string]any{"method": "GET"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			extra := map[string]any{"http-opts": tc.opts}
			if tc.network != "" {
				extra["network"] = tc.network
			}
			if tc.name == "tcp-non-host" {
				extra["header-type"] = "http"
			}
			vless := with(extra)
			if _, got := emitVLESS(vless, "test"); got != tc.keep {
				t.Fatalf("VLESS kept=%v, want %v", got, tc.keep)
			}
			vmess := with(extra)
			if tc.name == "tcp-get" {
				vmess["header-type"] = "http"
			}
			if _, got := emitVMess(vmess, "test", ""); got != tc.keep {
				t.Fatalf("VMess kept=%v, want %v", got, tc.keep)
			}
		})
	}
}

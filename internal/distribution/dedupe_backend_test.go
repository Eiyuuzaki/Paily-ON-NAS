package distribution

import (
	"fmt"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
)

func dedupeBackendEntry(t *testing.T, server, sni, path string, port int) *cache.NodeCacheEntry {
	t.Helper()
	raw := map[string]any{
		"name": fmt.Sprintf("b-%s-%d", sni, port), "type": "vless", "server": server,
		"port": port, "uuid": "00000000-0000-0000-0000-000000000001",
		"servername": sni, "network": "ws", "ws-opts": map[string]any{"path": path}, "tls": true,
	}
	n, err := node.New(raw)
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}
	return &cache.NodeCacheEntry{ProxyNode: n, Raw: "", Region: "HK", Server: server, Protocol: "vless"}
}

// P1-C: the dedupe key includes the backend service identity (SNI, ws path,
// protocol) — two services on one host must not collapse into one.
func TestDedupeSameServerKeepsDifferentBackends(t *testing.T) {
	SetSameServerDedup(true)
	t.Cleanup(func() { SetSameServerDedup(true) })

	a := dedupeBackendEntry(t, "93.184.216.9", "a.example", "/a", 443)
	b := dedupeBackendEntry(t, "93.184.216.9", "b.example", "/b", 443)
	if got := dedupeSameServer(currentSelection(), []*cache.NodeCacheEntry{a, b}); len(got) != 2 {
		t.Fatalf("different SNI backends must not collapse, got %d", len(got))
	}

	// Same server+SNI, different ws path = different backend.
	c := dedupeBackendEntry(t, "93.184.216.9", "a.example", "/c", 443)
	if got := dedupeSameServer(currentSelection(), []*cache.NodeCacheEntry{a, c}); len(got) != 2 {
		t.Fatalf("different ws path backends must not collapse, got %d", len(got))
	}

	// Identical backend → one survives.
	a2 := dedupeBackendEntry(t, "93.184.216.9", "a.example", "/a", 8443)
	if got := dedupeSameServer(currentSelection(), []*cache.NodeCacheEntry{a, a2}); len(got) != 1 {
		t.Fatalf("same backend should collapse to one, got %d", len(got))
	}
}

func dedupeTrojanBackendEntry(t *testing.T, server, sni, path string, port int) *cache.NodeCacheEntry {
	t.Helper()
	raw := map[string]any{
		"name": fmt.Sprintf("trojan-%s-%d", sni, port), "type": "trojan", "server": server,
		"port": port, "password": "fixture-password",
		"servername": sni, "network": "ws", "ws-opts": map[string]any{"path": path}, "tls": true,
	}
	n, err := node.New(raw)
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}
	return &cache.NodeCacheEntry{ProxyNode: n, Raw: "", Region: "HK", Server: server, Protocol: "trojan"}
}

// The dedupe key includes the protocol: a vless and a trojan service on
// one backend are different nodes, while identical same-protocol
// backends still collapse.
func TestDedupeSameServerKeepsDifferentProtocols(t *testing.T) {
	SetSameServerDedup(true)
	t.Cleanup(func() { SetSameServerDedup(true) })

	vless := dedupeBackendEntry(t, "93.184.216.9", "shared.example", "/service", 443)
	trojan := dedupeTrojanBackendEntry(t, "93.184.216.9", "shared.example", "/service", 443)
	if got := dedupeSameServer(currentSelection(), []*cache.NodeCacheEntry{vless, trojan}); len(got) != 2 {
		t.Fatalf("different protocols on the same backend must not collapse, got %d", len(got))
	}

	vlessDuplicate := dedupeBackendEntry(t, "93.184.216.9", "shared.example", "/service", 443)
	if got := dedupeSameServer(currentSelection(), []*cache.NodeCacheEntry{vless, vlessDuplicate}); len(got) != 1 {
		t.Fatalf("identical vless backends should collapse to one, got %d", len(got))
	}

	trojanDuplicate := dedupeTrojanBackendEntry(t, "93.184.216.9", "shared.example", "/service", 443)
	if got := dedupeSameServer(currentSelection(), []*cache.NodeCacheEntry{trojan, trojanDuplicate}); len(got) != 1 {
		t.Fatalf("identical trojan backends should collapse to one, got %d", len(got))
	}
}

func dedupeH2HTTPBackendEntry(t *testing.T, name, network string, opts map[string]any) *cache.NodeCacheEntry {
	t.Helper()
	raw := map[string]any{
		"name": name, "type": "vless", "server": "93.184.216.9",
		"port": 443, "uuid": "00000000-0000-0000-0000-000000000001",
		"tls": true, "network": network,
	}
	raw[network+"-opts"] = opts
	n, err := node.New(raw)
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}
	return &cache.NodeCacheEntry{ProxyNode: n, Raw: "", Region: "HK", Server: "93.184.216.9", Protocol: "vless"}
}

// F1-3: h2/http transport identity participates in same-server dedupe.
func TestDedupeSameServerKeepsDifferentH2HTTPBackends(t *testing.T) {
	SetSameServerDedup(true)
	t.Cleanup(func() { SetSameServerDedup(true) })

	tests := []struct {
		name    string
		network string
		first   map[string]any
		second  map[string]any
		want    int
	}{
		{
			name:    "different h2 hosts",
			network: "h2",
			first:   map[string]any{"host": []any{"a.example"}, "path": "/h2"},
			second:  map[string]any{"host": []any{"b.example"}, "path": "/h2"},
			want:    2,
		},
		{
			name:    "same h2 host set with different order and case",
			network: "h2",
			first:   map[string]any{"host": []any{"A.example", "b.example"}, "path": "/h2"},
			second:  map[string]any{"host": []any{"b.example", "a.example"}, "path": "/h2"},
			want:    1,
		},
		{
			name:    "different http paths",
			network: "http",
			first:   map[string]any{"method": "GET", "path": []any{"/a"}},
			second:  map[string]any{"method": "GET", "path": []any{"/b"}},
			want:    2,
		},
		{
			name:    "different http methods",
			network: "http",
			first:   map[string]any{"method": "GET", "path": []any{"/a"}},
			second:  map[string]any{"method": "POST", "path": []any{"/a"}},
			want:    2,
		},
		{
			name:    "identical h2",
			network: "h2",
			first:   map[string]any{"host": []any{"a.example"}, "path": "/h2"},
			second:  map[string]any{"host": []any{"a.example"}, "path": "/h2"},
			want:    1,
		},
		{
			name:    "http path order remains meaningful",
			network: "http",
			first:   map[string]any{"method": "GET", "path": []any{"/a", "/b"}},
			second:  map[string]any{"method": "GET", "path": []any{"/b", "/a"}},
			want:    2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			entries := []*cache.NodeCacheEntry{
				dedupeH2HTTPBackendEntry(t, "first", tt.network, tt.first),
				dedupeH2HTTPBackendEntry(t, "second", tt.network, tt.second),
			}
			if got := dedupeSameServer(currentSelection(), entries); len(got) != tt.want {
				t.Fatalf("kept %d entries, want %d", len(got), tt.want)
			}
		})
	}
}

package distribution

import (
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
)

func transportBackendEntry(t *testing.T, network string, opts map[string]any, port int) *cache.NodeCacheEntry {
	t.Helper()
	raw := map[string]any{
		"name": "backend", "type": "vless", "server": "93.184.216.91",
		"port": port, "uuid": "00000000-0000-0000-0000-000000000001",
		"servername": "backend.example", "network": network, "tls": true,
	}
	raw[network+"-opts"] = opts
	n, err := node.New(raw)
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}
	return &cache.NodeCacheEntry{
		ProxyNode: n,
		Region:    "HK",
		Server:    "93.184.216.91",
		Protocol:  "vless",
	}
}

func TestDedupeSameServerKeepsTransportBackends(t *testing.T) {
	sel := *currentSelection()
	sel.SameServerDedup = true
	tests := []struct {
		name    string
		network string
		a       map[string]any
		b       map[string]any
	}{
		{
			name: "grpc service", network: "grpc",
			a: map[string]any{"grpc-service-name": "service-a"},
			b: map[string]any{"grpc-service-name": "service-b"},
		},
		{
			name: "xhttp path", network: "xhttp",
			a: map[string]any{"path": "/a", "host": "edge.example"},
			b: map[string]any{"path": "/b", "host": "edge.example"},
		},
		{
			name: "xhttp host", network: "xhttp",
			a: map[string]any{"path": "/a", "host": "a.example"},
			b: map[string]any{"path": "/a", "host": "b.example"},
		},
		{
			name: "ws host", network: "ws",
			a: map[string]any{"path": "/a", "headers": map[string]any{"Host": "a.example"}},
			b: map[string]any{"path": "/a", "headers": map[string]any{"Host": "b.example"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := transportBackendEntry(t, tt.network, tt.a, 443)
			b := transportBackendEntry(t, tt.network, tt.b, 443)
			if got := dedupeSameServer(&sel, []*cache.NodeCacheEntry{a, b}); len(got) != 2 {
				t.Fatalf("distinct backend routes collapsed, got %d entries", len(got))
			}

			twin := transportBackendEntry(t, tt.network, tt.a, 8443)
			got := dedupeSameServer(&sel, []*cache.NodeCacheEntry{twin, a})
			if len(got) != 1 || got[0] != a {
				t.Fatalf("identical backend must retain 443, got %v", got)
			}
		})
	}
}

func TestDedupeBackendHostCase(t *testing.T) {
	sel := *currentSelection()
	sel.SameServerDedup = true
	for _, key := range []string{"Host", "host", "hOsT"} {
		t.Run(key, func(t *testing.T) {
			a := transportBackendEntry(t, "ws", map[string]any{
				"path": "/a", "headers": map[string]any{"Host": "EDGE.EXAMPLE"},
			}, 443)
			b := transportBackendEntry(t, "ws", map[string]any{
				"path": "/a", "headers": map[string]any{key: "edge.example"},
			}, 8443)
			if got := dedupeSameServer(&sel, []*cache.NodeCacheEntry{a, b}); len(got) != 1 {
				t.Fatalf("DNS Host casing split an identical backend, got %d", len(got))
			}
		})
	}

	a := transportBackendEntry(t, "xhttp", map[string]any{
		"path": "/a", "host": "EDGE.EXAMPLE",
	}, 443)
	b := transportBackendEntry(t, "xhttp", map[string]any{
		"path": "/a", "host": "edge.example",
	}, 8443)
	if got := dedupeSameServer(&sel, []*cache.NodeCacheEntry{a, b}); len(got) != 1 {
		t.Fatalf("xhttp host casing split an identical backend, got %d", len(got))
	}
}

func TestBackendHostMapShapes(t *testing.T) {
	tests := []struct {
		name    string
		headers any
	}{
		{name: "any map", headers: map[string]any{"Host": "edge.example"}},
		{name: "string map", headers: map[string]string{"host": "edge.example"}},
		{name: "mixed case", headers: map[string]string{"hOsT": "edge.example"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := backendHost(tt.headers); got != `["edge.example"]` {
				t.Fatalf("backendHost() = %q, want [\"edge.example\"]", got)
			}
		})
	}
}

func TestDedupeSameServerKeepsUnreadablePorts(t *testing.T) {
	sel := *currentSelection()
	sel.SameServerDedup = true

	good := dedupeBackendEntry(t, "93.184.216.92", "backend.example", "/a", 443)
	bad := *good
	bad.ProxyNode = nil
	bad.Score = 1

	if got := dedupeKey(nil); got != "" {
		t.Fatalf("nil entry has dedupe key %q", got)
	}
	if got := dedupeKey(&bad); got != "" {
		t.Fatalf("unreadable port has dedupe key %q", got)
	}
	got := dedupeSameServer(&sel, []*cache.NodeCacheEntry{&bad, good})
	if len(got) != 2 {
		t.Fatalf("unreadable-port entry collapsed with a renderable entry, got %d", len(got))
	}
}

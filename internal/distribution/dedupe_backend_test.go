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

	a := dedupeBackendEntry(t, "192.0.2.9", "a.example", "/a", 443)
	b := dedupeBackendEntry(t, "192.0.2.9", "b.example", "/b", 443)
	if got := dedupeSameServer(currentSelection(), []*cache.NodeCacheEntry{a, b}); len(got) != 2 {
		t.Fatalf("different SNI backends must not collapse, got %d", len(got))
	}

	// Same server+SNI, different ws path = different backend.
	c := dedupeBackendEntry(t, "192.0.2.9", "a.example", "/c", 443)
	if got := dedupeSameServer(currentSelection(), []*cache.NodeCacheEntry{a, c}); len(got) != 2 {
		t.Fatalf("different ws path backends must not collapse, got %d", len(got))
	}

	// Identical backend → one survives.
	a2 := dedupeBackendEntry(t, "192.0.2.9", "a.example", "/a", 8443)
	if got := dedupeSameServer(currentSelection(), []*cache.NodeCacheEntry{a, a2}); len(got) != 1 {
		t.Fatalf("same backend should collapse to one, got %d", len(got))
	}
}

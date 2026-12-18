package distribution

import (
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
)

func TestIsCFNodeOnRewrittenRaw(t *testing.T) {
	raw := `{"tls": true, "name": "CF-US-125", "port": 443, "type": "vless", "uuid": "00000000-0000-0000-0000-000000000001", "server": "192.0.2.1", "network": "ws", "ws-opts": {"path": "/?ed=2048", "headers": {"Host": "relay.example.com"}}, "security": "tls", "encryption": "none", "servername": "relay.example.com"}`
	if !isCFNode(raw) {
		t.Fatalf("isCFNode=false for rewritten raw")
	}
	e := &cache.NodeCacheEntry{Raw: raw, Server: "192.0.2.1", Region: "US", Protocol: "vless"}
	if got, want := egressIdentity(e), "srv:192.0.2.1"; got != want {
		t.Fatalf("identity = %q, want %q", got, want)
	}
	if isSkipCert(e) {
		t.Fatalf("skipcert should be false")
	}
	if isPlaintext(e) {
		t.Fatalf("tls:true => not plaintext")
	}
}

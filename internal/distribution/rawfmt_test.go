package distribution

import (
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
)

func TestIsCFNodeOnRewrittenRaw(t *testing.T) {
	raw := `{"tls": true, "name": "CF-US-125", "port": 443, "type": "vless", "uuid": "11111111-2222-4333-8444-555555555555", "server": "108.162.198.89", "network": "ws", "ws-opts": {"path": "/?ed=2048", "headers": {"Host": "relay.example.com"}}, "security": "tls", "encryption": "none", "servername": "relay.example.com"}`
	if !isCFNode(raw) {
		t.Fatalf("isCFNode=false for rewritten raw")
	}
	e := &cache.NodeCacheEntry{Raw: raw, Server: "108.162.198.89", Region: "US", Protocol: "vless"}
	if got, want := egressIdentity(e), "srv:108.162.198.89"; got != want {
		t.Fatalf("identity = %q, want %q", got, want)
	}
	if isSkipCert(e) {
		t.Fatalf("skipcert should be false")
	}
	if isPlaintext(e) {
		t.Fatalf("tls:true => not plaintext")
	}
}

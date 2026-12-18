package node

import (
	"net"
	"testing"
)

func TestIsUnroutableServer(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "127.0.0.10", "0.0.0.0",
		net.IPv4(10, 0, 0, 1).String(), net.IPv4(192, 168, 0, 1).String(),
		net.IPv4(172, 16, 0, 1).String(), net.IPv4(172, 31, 255, 255).String(),
		"169.254.1.1", "100.64.0.1", "100.127.255.254",
		"::1", "fe80::1", "fd00::1",
	}
	for _, s := range blocked {
		if !isUnroutableServer(s) {
			t.Errorf("%s should be unroutable", s)
		}
	}
	allowed := []string{
		"104.21.22.222", "172.66.129.76", "172.67.207.38", "1.1.1.1",
		"example.com", "relay.example.com", "2606:4700:3036::6815:16de", "",
		"100.63.255.255", "100.128.0.1",
	}
	for _, s := range allowed {
		if isUnroutableServer(s) {
			t.Errorf("%s should be routable", s)
		}
	}
}

// A node whose type, server or port is missing must not share one empty hash:
// every such entry would otherwise be merged into a single polluted row.
func TestNodeHashRejectsIncompleteIdentity(t *testing.T) {
	cases := []map[string]any{
		{"server": "example.com", "port": 443},     // missing type
		{"type": "vless", "port": 443},             // missing server
		{"type": "vless", "server": "example.com"}, // missing port
	}
	for i, input := range cases {
		if got := nodeHash(input); got != "" {
			t.Errorf("case %d: nodeHash() = %q, want empty for incomplete identity", i, got)
		}
	}
	valid := nodeHash(map[string]any{"type": "vless", "server": "example.com", "port": 443})
	if valid == "" {
		t.Error("complete identity should produce a non-empty hash")
	}
}

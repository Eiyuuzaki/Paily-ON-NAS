package cache

import (
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
)

// A domestic plaintext node WITH username+password credentials may serve
// as a chain entry: the entry hop only relays an already-encrypted
// tunnel, so it never sees content. http/socks5 authenticate with
// username+password only — a uuid/auth field or a lone half-credential
// proves nothing (audit 5-4).
func TestChainEntryCandidate_CNWithCredentials(t *testing.T) {
	n := &model.Node{Region: "CN", Protocol: "socks5"}
	if !chainEntryCandidate(n, map[string]any{"username": "u", "password": "p"}) {
		t.Error("CN socks5 with username+password should qualify as chain entry")
	}
	for name, raw := range map[string]map[string]any{
		"uuid only":       {"uuid": "cred-value"},
		"username only":   {"username": "u"},
		"password only":   {"password": "p"},
		"blank password":  {"username": "u", "password": "  "},
		"blank username":  {"username": " ", "password": "p"},
		"auth only":       {"auth": "cred-value"},
		"non-string pair": {"username": 1, "password": "p"},
	} {
		if chainEntryCandidate(n, raw) {
			t.Errorf("%s must not qualify as chain entry", name)
		}
	}
}

// Without credentials anyone could impersonate the relay and hijack the
// tunnel, so the node must not be kept.
func TestChainEntryCandidate_NoCredentials(t *testing.T) {
	n := &model.Node{Region: "CN", Protocol: "http"}
	if chainEntryCandidate(n, map[string]any{"server": "test.example.invalid"}) {
		t.Error("credential-less node must not qualify")
	}
	if chainEntryCandidate(n, nil) {
		t.Error("nil raw map must not qualify")
	}
	if chainEntryCandidate(n, map[string]any{"username": "", "password": ""}) {
		t.Error("empty credentials must not qualify")
	}
}

// MF-4: use normalized regions for the CN-only domestic entry allowance.
// Credentials remain mandatory; HK does not qualify.
func TestChainEntryCandidate_HTTPNormalizedRegions(t *testing.T) {
	for _, tt := range []struct {
		name   string
		region string
		raw    map[string]any
		want   bool
	}{
		{
			name:   "noncanonical CN with credentials",
			region: " cn ",
			raw:    map[string]any{"username": "u", "password": "p"},
			want:   true,
		},
		{
			name:   "HK with credentials rejected",
			region: "HK",
			raw:    map[string]any{"username": "u", "password": "p"},
			want:   false,
		},
		{
			name:   "noncanonical CN without credentials",
			region: " cn ",
			raw:    map[string]any{"server": "relay.example.test"},
			want:   false,
		},
		{
			name:   "HK without credentials",
			region: "HK",
			raw:    map[string]any{"server": "relay.example.test"},
			want:   false,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			n := &model.Node{Region: tt.region, Protocol: "http"}
			if got := chainEntryCandidate(n, tt.raw); got != tt.want {
				t.Fatalf("chainEntryCandidate(region=%q, http) = %v, want %v", tt.region, got, tt.want)
			}
		})
	}
}

// The entry allowance is scoped to domestic nodes: an overseas plaintext node
// gains nothing from being a relay and stays excluded.
func TestChainEntryCandidate_NonCNRejected(t *testing.T) {
	for _, region := range []string{"US", "DE", "NL", ""} {
		n := &model.Node{Region: region, Protocol: "socks5"}
		if chainEntryCandidate(n, map[string]any{"username": "u", "password": "p"}) {
			t.Errorf("region %q must not qualify as chain entry", region)
		}
	}
}

// Only relay-capable protocols qualify; a CN vless node is already handled by
// the normal exit path and needs no special casing.
func TestChainEntryCandidate_ProtocolScope(t *testing.T) {
	raw := map[string]any{"username": "u", "password": "p"}
	for _, p := range []string{"vless", "vmess", "trojan", "ss"} {
		n := &model.Node{Region: "CN", Protocol: p}
		if chainEntryCandidate(n, raw) {
			t.Errorf("protocol %q should not use the entry-only path", p)
		}
	}
}

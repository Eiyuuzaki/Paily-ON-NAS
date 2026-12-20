package node

import (
	"testing"

	pailyfetchnode "github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
)

func TestNodeHashMatchesPailyFetch(t *testing.T) {
	samples := []map[string]any{
		{"type": "trojan", "server": "EXAMPLE.COM.", "port": float64(443), "password": "%252B"},
		{"type": "trojan", "server": "example.com", "port": "443", "password": "+"},
		{"type": "trojan", "server": "example.com", "port": 443.5, "password": "+"},
		{"type": "trojan", "server": "example.com", "port": 65536, "password": "+"},
		{"type": "vless", "server": "[2001:0db8::1]", "port": 443, "uuid": "u"},
		{"type": "vless", "server": "2001:db8::1", "port": 443, "uuid": "u"},
		{"type": "unknown", "server": "EXAMPLE.COM.", "port": 443, "password": "x", "custom": "y"},
	}
	for _, sample := range samples {
		if got, want := nodeHash(sample), pailyfetchnode.Hash(sample); got != want {
			t.Errorf("hash mismatch for %#v: internal=%q fetch=%q", sample, got, want)
		}
	}
}

// The rotating-hostname scheme observed from ikuuu (2026-11-18): the same
// backend is republished under a new random label on every request.
func TestHashIdentityServerCollapsesSameBackend(t *testing.T) {
	// Same backend (jp06-jz-vm0) seen with three different rotating labels.
	same := []string{
		"15ofrbw-g03.jp06-jz-vm0.entry.fr0528.art",
		"7phwdel-g03.jp06-jz-vm0.entry.fr0528.art",
		"n6wzrbw-g03.jp06-jz-vm0.entry.fr0528.art",
	}
	want := "g03.jp06-jz-vm0.entry.fr0528.art"
	for _, in := range same {
		if got := pailyfetchnode.HashIdentityServer(in); got != want {
			t.Errorf("pailyfetchnode.HashIdentityServer(%q) = %q, want %q", in, got, want)
		}
	}
}

// Different backends must stay different even after normalization.
func TestHashIdentityServerKeepsBackendsSeparate(t *testing.T) {
	a := pailyfetchnode.HashIdentityServer("15ofrbw-g03.jp06-jz-vm0.entry.fr0528.art")
	b := pailyfetchnode.HashIdentityServer("npwwebx-g03.jp04-1d-vm0.entry.fr0528.art")
	if a == b {
		t.Fatalf("distinct backends collapsed to %q", a)
	}
}

// Everything else must keep its identity: IPs, ordinary hostnames, and labels
// that are not a plausible rotating token.
func TestHashIdentityServerLeavesOthersAlone(t *testing.T) {
	untouched := []string{
		"1.2.3.4",
		"104.17.169.1",
		"2406:da18:1ec6:2e00:7626:1f1e:79d8:cd16",
		"relay.example.com",
		"04535dt.us8.h1clayd.click",
		"88f7008b-tmm5c0-tonrqx-1khwf.nw4.hyhuawei.example",
		"verylongprefix-g03.jp01.entry.example", // label too long
		"short-g03.jp01.entry.example",          // label too short
		"-g03.jp01.entry.example",               // empty label
		"ABC1234-g03.jp01.entry.example",        // uppercase is not a rotating token
	}
	for _, in := range untouched {
		if got := pailyfetchnode.HashIdentityServer(in); got != in {
			t.Errorf("pailyfetchnode.HashIdentityServer(%q) = %q, want unchanged", in, got)
		}
	}
}

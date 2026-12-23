package traffic

import "testing"

func TestNormalizeProxyTypeAuditAliases(t *testing.T) {
	cases := map[string]string{
		"hy2":         "hysteria2",
		"Hysteria2":   "hysteria2",
		"socks":       "socks5",
		"Socks5":      "socks5",
		"Shadowsocks": "ss",
		"SSH":         "ssh",
	}
	for in, want := range cases {
		if got := normalizeProxyType(in); got != want {
			t.Fatalf("normalizeProxyType(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestIndividualProxyTypesIncludesAuditProtocols(t *testing.T) {
	for _, typ := range []string{"ssh", "naive", "mieru", "sudoku"} {
		if !individualProxyTypes[normalizeProxyType(typ)] {
			t.Fatalf("individualProxyTypes missing %q", typ)
		}
	}
}

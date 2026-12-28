package node

import "testing"

func TestNormalizeIngestProtocol(t *testing.T) {
	cases := map[string]string{
		" VMESS ": "vmess",
		"hy2":     "hysteria2",
		" SOCKS ": "socks5",
		"direct":  "",
		"reject":  "",
		"dns":     "",
		"pass":    "",
	}
	for in, want := range cases {
		if got := normalizeIngestProtocol(in); got != want {
			t.Fatalf("normalizeIngestProtocol(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestStripIdentityAliases(t *testing.T) {
	fields := map[string]interface{}{
		"server": "public.example", "Server": "127.0.0.1",
		"type": "vless", "Type": "trojan",
		"port": float64(443), "Port": float64(80),
		"password": "CHANGE_ME", "Password": "CHANGE_ME_ADMIN_PASSWORD",
		"alterId": float64(0), "AlterId": float64(64),
	}
	stripIdentityAliases(fields)
	for _, alias := range []string{"Server", "Type", "Port", "Password", "AlterId"} {
		if _, ok := fields[alias]; ok {
			t.Fatalf("alias key %q survived", alias)
		}
	}
	for _, canonical := range []string{"server", "type", "port", "password", "alterId"} {
		if _, ok := fields[canonical]; !ok {
			t.Fatalf("canonical key %q was removed", canonical)
		}
	}
}

// A source-supplied dialer-proxy references the source's own config and
// dangles after distribution renaming; ingest strips every spelling so
// the stored raw is a plain direct node in all formats.
func TestStripDialerProxy(t *testing.T) {
	fields := map[string]interface{}{
		"server": "exit.example", "type": "vless", "port": float64(443),
		"dialer-proxy": "source-relay", "Dialer_Proxy": "other-relay",
	}
	stripDialerProxy(fields)
	for k := range fields {
		if k == "dialer-proxy" || k == "Dialer_Proxy" {
			t.Fatalf("dialer-proxy spelling %q survived ingest", k)
		}
	}
	if fields["server"] != "exit.example" || fields["type"] != "vless" {
		t.Fatalf("unrelated fields removed: %v", fields)
	}
}

func TestEndpointKeyNormalizesServer(t *testing.T) {
	if endpointKey("Example.COM.", 443) != endpointKey("example.com", 443) {
		t.Fatal("endpointKey must normalize server spelling")
	}
}

func TestIsUnroutableServerZonesAndDocumentationRanges(t *testing.T) {
	for _, srv := range []string{
		"fe80::1%eth0", "fd00::1%eth0", "::1%lo",
		"192.0.2.1", "198.51.100.1", "203.0.113.1", "192.0.0.1",
		"2001:db8::1", "100::1",
		// IPv4-embedding transition ranges: NAT64 (well-known and
		// local-use), 6to4, Teredo.
		"64:ff9b::a9fe:a9fe", "64:ff9b::808:808", "64:ff9b:1::1",
		"2002:7f00:1::1", "2002:808:808::1", "2001:0::1",
	} {
		if !IsUnroutableServer(srv) {
			t.Fatalf("%s should be unroutable", srv)
		}
	}
	if IsUnroutableServer("example.com") {
		t.Fatal("hostnames are not judged by the literal-IP gate")
	}
	if IsUnroutableServer("93.184.216.34") {
		t.Fatal("public IP should be routable")
	}
	// Neighbours of the transition prefixes stay routable: Teredo is
	// only 2001:0000::/32, not the whole 2001::/16.
	for _, srv := range []string{"2001:4860:4860::8888", "2001:db9::1", "64:ff9c::1"} {
		if IsUnroutableServer(srv) {
			t.Fatalf("%s should be routable", srv)
		}
	}
}

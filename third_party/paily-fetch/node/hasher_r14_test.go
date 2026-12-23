package node

import "testing"

// R14/C-05: an empty Host header must not mask a case-variant real
// Host, and empty-Host must hash like missing-Host.
func TestHashEmptyHostHeaderDoesNotMaskVariant(t *testing.T) {
	base := map[string]any{"type": "vmess", "server": "example.com", "port": float64(443), "uuid": "u", "network": "ws"}
	withEmptyAndReal := cloneNodeMap(base)
	withEmptyAndReal["ws-opts"] = map[string]any{"headers": map[string]any{"Host": "", "HOST": "real.example"}}
	withReal := cloneNodeMap(base)
	withReal["ws-opts"] = map[string]any{"headers": map[string]any{"Host": "real.example"}}
	if Hash(withEmptyAndReal) != Hash(withReal) {
		t.Fatal("empty Host masked the case-variant real Host")
	}
	emptyOnly := cloneNodeMap(base)
	emptyOnly["ws-opts"] = map[string]any{"headers": map[string]any{"Host": ""}}
	noHost := cloneNodeMap(base)
	noHost["ws-opts"] = map[string]any{"headers": map[string]any{}}
	if Hash(emptyOnly) != Hash(noHost) {
		t.Fatal("empty Host must hash like missing Host")
	}
	otherReal := cloneNodeMap(base)
	otherReal["ws-opts"] = map[string]any{"headers": map[string]any{"Host": "", "HOST": "other.example"}}
	mustDifferentHash(t, withEmptyAndReal, otherReal, "different real Host behind empty Host")
	// Empty host list forms on xhttp/h2 also collapse to missing.
	xEmpty := map[string]any{"type": "vless", "server": "example.com", "port": float64(443), "uuid": "u", "network": "xhttp",
		"xhttp-opts": map[string]any{"path": "/a", "host": []any{""}}}
	xMissing := map[string]any{"type": "vless", "server": "example.com", "port": float64(443), "uuid": "u", "network": "xhttp",
		"xhttp-opts": map[string]any{"path": "/a"}}
	if Hash(xEmpty) != Hash(xMissing) {
		t.Fatal("empty xhttp host list must hash like missing host")
	}
}

// R14/C-06: security defaults normalize to empty and tls:true unifies
// with security:"tls".
func TestHashSecurityNormalization(t *testing.T) {
	vless := map[string]any{"type": "vless", "server": "example.com", "port": float64(443), "uuid": "u"}
	tlsFalse := cloneNodeMap(vless)
	tlsFalse["tls"] = false
	if Hash(vless) != Hash(tlsFalse) {
		t.Fatal("tls:false must dedupe with omitted tls")
	}
	secNone := cloneNodeMap(vless)
	secNone["security"] = "none"
	if Hash(vless) != Hash(secNone) {
		t.Fatal("vless security:none must dedupe with omitted security")
	}
	tlsTrue := cloneNodeMap(vless)
	tlsTrue["tls"] = true
	secTLS := cloneNodeMap(vless)
	secTLS["security"] = "tls"
	if Hash(tlsTrue) != Hash(secTLS) {
		t.Fatal("tls:true must dedupe with security:tls")
	}
	mustDifferentHash(t, vless, tlsTrue, "tls:true vs omitted")

	vmess := map[string]any{"type": "vmess", "server": "example.com", "port": float64(443), "uuid": "u"}
	auto := cloneNodeMap(vmess)
	auto["security"] = "auto"
	if Hash(vmess) != Hash(auto) {
		t.Fatal("vmess security:auto must dedupe with omitted security")
	}
	none := cloneNodeMap(vmess)
	none["security"] = "none"
	mustDifferentHash(t, vmess, none, "vmess security:none is explicit no-encryption, not the auto default")
}

// R14/C-07: *-opts top-level keys and their nested identity keys fold
// case variants to canonical spelling.
func TestNormalizeIdentityKeysOpts(t *testing.T) {
	fields := map[string]any{
		"WS-Opts":      map[string]any{"Path": "/a", "Headers": map[string]any{"Host": "h.example"}},
		"Reality-Opts": map[string]any{"Public-Key": "k", "Short-Id": "ab"},
		"GRPC-Opts":    map[string]any{"Grpc-Service-Name": "svc"},
	}
	if !NormalizeIdentityKeys(fields) {
		t.Fatal("expected change")
	}
	ws, ok := fields["ws-opts"].(map[string]any)
	if !ok || ws["path"] != "/a" {
		t.Fatalf("ws-opts not folded: %v", fields)
	}
	headers, ok := ws["headers"].(map[string]any)
	if !ok || headers["Host"] != "h.example" {
		t.Fatalf("headers key not folded or header name mangled: %v", ws)
	}
	reality, ok := fields["reality-opts"].(map[string]any)
	if !ok || reality["public-key"] != "k" || reality["short-id"] != "ab" {
		t.Fatalf("reality-opts not folded: %v", fields)
	}
	grpc, ok := fields["grpc-opts"].(map[string]any)
	if !ok || grpc["grpc-service-name"] != "svc" {
		t.Fatalf("grpc-opts not folded: %v", fields)
	}
	for _, alias := range []string{"WS-Opts", "Reality-Opts", "GRPC-Opts"} {
		if _, ok := fields[alias]; ok {
			t.Fatalf("alias %s survived", alias)
		}
	}

	// Canonical wins beside an alias, at both levels.
	beside := map[string]any{
		"ws-opts": map[string]any{"path": "/good", "Path": "/evil"},
		"WS-Opts": map[string]any{"path": "/evil2"},
	}
	NormalizeIdentityKeys(beside)
	if got := beside["ws-opts"].(map[string]any)["path"]; got != "/good" {
		t.Fatalf("canonical path overwritten: %v", beside)
	}

	// After folding, a variant-spelled node hashes like the canonical one.
	variant := map[string]any{"type": "vless", "server": "example.com", "port": float64(443), "uuid": "u", "network": "ws",
		"WS-Opts": map[string]any{"Path": "/a", "Headers": map[string]any{"Host": "h.example"}}}
	NormalizeIdentityKeys(variant)
	canonical := map[string]any{"type": "vless", "server": "example.com", "port": float64(443), "uuid": "u", "network": "ws",
		"ws-opts": map[string]any{"path": "/a", "headers": map[string]any{"Host": "h.example"}}}
	if Hash(variant) != Hash(canonical) {
		t.Fatal("variant opts spelling must hash like canonical after folding")
	}
}

// R14 cross-review: vmess transport-security spellings normalize like
// vless; cipher-class vmess security still distinguishes.
func TestHashVmessSecurityNormalization(t *testing.T) {
	base := map[string]any{"type": "vmess", "server": "example.com", "port": float64(443), "uuid": "u"}
	withSecurity := func(value string) map[string]any {
		node := cloneNodeMap(base)
		node["security"] = value
		return node
	}
	tlsTrue := cloneNodeMap(base)
	tlsTrue["tls"] = true
	if Hash(withSecurity("true")) != Hash(withSecurity("tls")) ||
		Hash(withSecurity("true")) != Hash(tlsTrue) {
		t.Fatal("vmess security true/tls and tls:true must hash equally")
	}
	if Hash(withSecurity("false")) != Hash(base) {
		t.Fatal("vmess security:false must hash like omitted security")
	}
	mustDifferentHash(t, withSecurity("aes-128-gcm"), withSecurity("chacha20-poly1305"), "vmess cipher security aes vs chacha")
	mustDifferentHash(t, withSecurity("chacha20-poly1305"), withSecurity("none"), "vmess cipher security chacha vs none")
	mustDifferentHash(t, withSecurity("none"), base, "vmess security:none vs omitted")
}

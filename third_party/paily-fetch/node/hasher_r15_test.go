package node

import "testing"

// (audit R15/C-03): vmess cipher security stays in vmess-security.
func TestHashR15VmessSecuritySplit(t *testing.T) {
	base := map[string]any{"type": "vmess", "server": "example.com", "port": float64(443), "uuid": "u"}
	for _, security := range []string{"none", "aes-128-gcm"} {
		withoutTLS := cloneNodeMap(base)
		withoutTLS["security"] = security
		withFalse := cloneNodeMap(withoutTLS)
		withFalse["tls"] = false
		if Hash(withoutTLS) != Hash(withFalse) {
			t.Fatalf("tls:false changed vmess %s identity", security)
		}
	}
	withTLS := cloneNodeMap(base)
	withTLS["tls"] = true
	withTLS["security"] = "none"
	withoutTLS := cloneNodeMap(base)
	withoutTLS["tls"] = false
	withoutTLS["security"] = "none"
	mustDifferentHash(t, withTLS, withoutTLS, "vmess tls transport security")
}

// (audit R15/C-03): reality transport spelling normalizes to TLS.
func TestHashR15RealitySecurityNormalization(t *testing.T) {
	opts := map[string]any{"public-key": "k"}
	reality := map[string]any{"type": "vless", "server": "example.com", "port": float64(443), "uuid": "u",
		"security": "reality", "reality-opts": opts}
	tls := cloneNodeMap(reality)
	tls["security"] = ""
	tls["tls"] = true
	delete(tls, "security")
	if Hash(reality) != Hash(tls) {
		t.Fatal("reality security did not normalize to tls")
	}
}

// (audit R15/C-04): explicit ECH is part of node identity.
func TestHashR15ECHIdentity(t *testing.T) {
	base := map[string]any{"type": "vless", "server": "example.com", "port": float64(443), "uuid": "u", "tls": true}
	legacy := cloneNodeMap(base)
	legacy["ech"] = "AQID"
	mustDifferentHash(t, base, legacy, "legacy ECH")

	native := cloneNodeMap(base)
	native["ech-opts"] = map[string]any{"enable": true, "config": "AQID"}
	if Hash(legacy) != Hash(native) {
		t.Fatal("legacy and native ECH differ")
	}

	different := cloneNodeMap(native)
	different["ech-opts"] = map[string]any{"enable": true, "config": "BAUG"}
	mustDifferentHash(t, native, different, "different ECH config")

	disabled := cloneNodeMap(base)
	disabled["ech-opts"] = map[string]any{"enable": false}
	mustDifferentHash(t, base, disabled, "explicit ECH disable")

	enabledNoConfig := cloneNodeMap(base)
	enabledNoConfig["ech-opts"] = map[string]any{"enable": true}
	mustDifferentHash(t, base, enabledNoConfig, "ECH DNS lookup")
	mustDifferentHash(t, disabled, enabledNoConfig, "ECH disabled versus lookup")

	fields := map[string]any{
		"ech":      "AQID",
		"ECH-Opts": map[string]any{"Enable": false, "Config": "AQID"},
	}
	if !NormalizeIdentityKeys(fields) {
		t.Fatal("expected ECH keys to be normalized")
	}
	opts, ok := fields["ech-opts"].(map[string]any)
	if !ok {
		t.Fatalf("missing normalized ech-opts: %v", fields)
	}
	if _, ok := opts["Enable"]; ok {
		t.Fatalf("Enable key was not folded: %v", opts)
	}
	if _, ok := opts["Config"]; ok {
		t.Fatalf("Config key was not folded: %v", opts)
	}
	ech, ok := ExplicitECH(fields)
	if !ok || ech.Enabled {
		t.Fatalf("native disabled ECH did not override legacy ECH: %#v, %v", ech, ok)
	}
}

// (audit R15/C-05): reality short-id contributes normalized identity.
func TestHashR15RealityShortID(t *testing.T) {
	base := map[string]any{"type": "vless", "server": "example.com", "port": float64(443), "uuid": "u",
		"reality-opts": map[string]any{"short-id": "ab"}}
	upper := cloneNodeMap(base)
	upper["reality-opts"] = map[string]any{"short-id": "AB"}
	if Hash(base) != Hash(upper) {
		t.Fatal("reality short-id case changed identity")
	}
	other := cloneNodeMap(base)
	other["reality-opts"] = map[string]any{"short-id": "cd"}
	mustDifferentHash(t, base, other, "different reality short-id")
	missing := cloneNodeMap(base)
	missing["reality-opts"] = map[string]any{}
	mustDifferentHash(t, base, missing, "missing reality short-id")
}

// (audit R15/C-03): reality-opts pin TLS even with explicit tls:false.
func TestHashR15RealityOptsPinTLS(t *testing.T) {
	opts := map[string]any{"public-key": "k", "short-id": "ab"}
	off := map[string]any{"type": "vless", "server": "example.com", "port": float64(443), "uuid": "u",
		"tls": false, "reality-opts": opts}
	on := cloneNodeMap(off)
	on["tls"] = true
	if Hash(off) != Hash(on) {
		t.Fatal("tls:false with reality-opts must hash like tls:true")
	}
}

// (audit R15/C-04): empty/malformed explicit ECH presence is distinct
// from absent, since it blocks ECH-proof attachment downstream.
func TestHashR15ECHPresence(t *testing.T) {
	base := map[string]any{"type": "vless", "server": "example.com", "port": float64(443), "uuid": "u", "tls": true}
	empty := cloneNodeMap(base)
	empty["ech-opts"] = map[string]any{}
	mustDifferentHash(t, base, empty, "empty ech-opts presence")
	malformed := cloneNodeMap(base)
	malformed["ech-opts"] = map[string]any{"enable": true, "config": "!!!not-base64!!!"}
	mustDifferentHash(t, base, malformed, "malformed ech config presence")
}

// (audit R15/C-03): vmess transport spelling security:"tls" still
// normalizes to TLS, not into the cipher-only vmess-security part.
func TestHashR15VmessTLSSpelling(t *testing.T) {
	base := map[string]any{"type": "vmess", "server": "example.com", "port": float64(443), "uuid": "u"}
	secTLS := cloneNodeMap(base)
	secTLS["security"] = "tls"
	tlsTrue := cloneNodeMap(base)
	tlsTrue["tls"] = true
	if Hash(secTLS) != Hash(tlsTrue) {
		t.Fatal("vmess security:tls must hash like tls:true")
	}
}

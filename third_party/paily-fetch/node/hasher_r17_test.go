package node

import "testing"

func TestHashR17HysteriaCredentials(t *testing.T) {
	base := map[string]any{"type": "hysteria", "server": "example.com", "port": 443}
	first := cloneNodeMap(base)
	first["auth-str"] = "first"
	second := cloneNodeMap(base)
	second["auth-str"] = "second"
	if Hash(first) == Hash(second) {
		t.Fatal("different auth-str values produced the same hash")
	}

	encoded := cloneNodeMap(base)
	encoded["auth"] = "Zmlyc3Q="
	if Hash(encoded) != Hash(first) {
		t.Fatal("base64 auth and auth-str produced different hashes")
	}

	passwordA := cloneNodeMap(base)
	passwordA["password"] = "first"
	passwordB := cloneNodeMap(base)
	passwordB["password"] = "second"
	if Hash(passwordA) == Hash(passwordB) {
		t.Fatal("different fallback passwords produced the same hash")
	}
}

func TestHashR17NaiveCredentialsAndNormalization(t *testing.T) {
	base := map[string]any{
		"type": "naive", "server": "example.com", "port": 443,
		"username": "user", "password": "pass", "sni": "example.com", "tls": true,
	}
	variants := []map[string]any{
		{"type": "naive", "server": "example.com", "port": 443,
			"username": "user", "password": "pass", "sni": "EXAMPLE.COM", "security": "tls"},
		{"type": "naive", "server": "example.com", "port": 443,
			"username": "user", "password": "pass", "sni": "example.com", "tls": true,
			"ech-opts": map[string]any{"enable": false, "config": "AQID"}},
		{"type": "naive", "server": "example.com", "port": 443,
			"username": "user", "password": "pass", "sni": "example.com", "tls": true,
			"ech-opts": map[string]any{"enable": false, "config": "BAUG"}},
	}
	if Hash(base) != Hash(variants[0]) {
		t.Fatal("equivalent naive TLS and SNI spelling produced a different hash")
	}
	if Hash(variants[1]) != Hash(variants[2]) {
		t.Fatal("disabled ECH config changed the naive hash")
	}
	changed := cloneNodeMap(base)
	changed["password"] = "other"
	if Hash(base) == Hash(changed) {
		t.Fatal("different naive passwords produced the same hash")
	}
}

func TestHashR17SSHAndMasqueCredentials(t *testing.T) {
	ssh := map[string]any{
		"type": "ssh", "server": "example.com", "port": 22,
		"username": "user", "password": "pass", "private-key": "key-one",
		"sni": "EXAMPLE.COM",
	}
	sshKeyChanged := cloneNodeMap(ssh)
	sshKeyChanged["private-key"] = "key-two"
	if Hash(ssh) == Hash(sshKeyChanged) {
		t.Fatal("different ssh private keys produced the same hash")
	}
	sshSNIChanged := cloneNodeMap(ssh)
	sshSNIChanged["sni"] = "example.com"
	if Hash(ssh) != Hash(sshSNIChanged) {
		t.Fatal("ssh SNI case difference changed the hash")
	}

	masque := map[string]any{
		"type": "masque", "server": "example.com", "port": 443,
		"private-key": "key-one", "public-key": "public",
	}
	masqueKeyChanged := cloneNodeMap(masque)
	masqueKeyChanged["private-key"] = "key-two"
	if Hash(masque) == Hash(masqueKeyChanged) {
		t.Fatal("different masque private keys produced the same hash")
	}
}

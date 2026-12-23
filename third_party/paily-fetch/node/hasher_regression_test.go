package node

import "testing"

func cloneNodeMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func mustDifferentHash(t *testing.T, a, b map[string]any, msg string) {
	t.Helper()
	if Hash(a) == Hash(b) {
		t.Fatalf("%s: hashes should differ", msg)
	}
}

func TestHashNumericCredentials(t *testing.T) {
	base := map[string]any{
		"type": "trojan", "server": "example.com", "port": float64(443),
	}
	a := cloneNodeMap(base)
	a["password"] = float64(123456)
	b := cloneNodeMap(base)
	b["password"] = float64(654321)
	if Hash(a) == Hash(b) {
		t.Fatal("numeric passwords collapsed to the same hash")
	}
	c := cloneNodeMap(base)
	c["password"] = "123456"
	if Hash(a) != Hash(c) {
		t.Fatal("numeric and string credentials should canonicalize to the same value")
	}
}

func TestHashBoolCredential(t *testing.T) {
	a := map[string]any{
		"type": "wireguard", "server": "example.com", "port": float64(443),
		"private-key": true,
	}
	b := map[string]any{
		"type": "wireguard", "server": "example.com", "port": float64(443),
		"private-key": "true",
	}
	if Hash(a) != Hash(b) {
		t.Fatal("bool and string credentials should canonicalize to the same value")
	}
}

func TestHashIncludesTransportAndProtocolIdentity(t *testing.T) {
	tests := []struct {
		name  string
		left  map[string]any
		right map[string]any
	}{
		{
			name: "xhttp path",
			left: map[string]any{
				"type": "vless", "server": "example.com", "port": float64(443), "uuid": "u",
				"network": "xhttp", "xhttp-opts": map[string]any{"path": "/a", "host": "h"},
			},
			right: map[string]any{
				"type": "vless", "server": "example.com", "port": float64(443), "uuid": "u",
				"network": "xhttp", "xhttp-opts": map[string]any{"path": "/b", "host": "h"},
			},
		},
		{
			name: "h2 host",
			left: map[string]any{
				"type": "vless", "server": "example.com", "port": float64(443), "uuid": "u",
				"network": "h2", "h2-opts": map[string]any{"host": "a.example"},
			},
			right: map[string]any{
				"type": "vless", "server": "example.com", "port": float64(443), "uuid": "u",
				"network": "h2", "h2-opts": map[string]any{"host": "b.example"},
			},
		},
		{
			name: "http method",
			left: map[string]any{
				"type": "vless", "server": "example.com", "port": float64(443), "uuid": "u",
				"network": "http", "http-opts": map[string]any{"method": "GET"},
			},
			right: map[string]any{
				"type": "vless", "server": "example.com", "port": float64(443), "uuid": "u",
				"network": "http", "http-opts": map[string]any{"method": "POST"},
			},
		},
		{
			name: "ws host header",
			left: map[string]any{
				"type": "vmess", "server": "example.com", "port": float64(443), "uuid": "u",
				"network": "ws", "ws-opts": map[string]any{"headers": map[string]any{"Host": "a.example"}},
			},
			right: map[string]any{
				"type": "vmess", "server": "example.com", "port": float64(443), "uuid": "u",
				"network": "ws", "ws-opts": map[string]any{"headers": map[string]any{"Host": "b.example"}},
			},
		},
		{
			name: "sni and servername both count",
			left: map[string]any{
				"type": "trojan", "server": "example.com", "port": float64(443), "password": "p",
				"sni": "a.example",
			},
			right: map[string]any{
				"type": "trojan", "server": "example.com", "port": float64(443), "password": "p",
				"servername": "a.example",
			},
		},
		{
			name: "ss cipher",
			left: map[string]any{
				"type": "ss", "server": "example.com", "port": float64(443), "password": "p",
				"cipher": "aes-128-gcm",
			},
			right: map[string]any{
				"type": "ss", "server": "example.com", "port": float64(443), "password": "p",
				"cipher": "chacha20-poly1305",
			},
		},
		{
			name: "vmess alterId",
			left: map[string]any{
				"type": "vmess", "server": "example.com", "port": float64(443), "uuid": "u",
				"alterId": float64(0),
			},
			right: map[string]any{
				"type": "vmess", "server": "example.com", "port": float64(443), "uuid": "u",
				"alterId": float64(64),
			},
		},
		{
			name: "hysteria2 obfs password",
			left: map[string]any{
				"type": "hysteria2", "server": "example.com", "port": float64(443), "password": "p",
				"obfs": "salamander", "obfs-password": "a",
			},
			right: map[string]any{
				"type": "hysteria2", "server": "example.com", "port": float64(443), "password": "p",
				"obfs": "salamander", "obfs-password": "b",
			},
		},
		{
			name: "vless encryption",
			left: map[string]any{
				"type": "vless", "server": "example.com", "port": float64(443), "uuid": "u",
				"encryption": "none",
			},
			right: map[string]any{
				"type": "vless", "server": "example.com", "port": float64(443), "uuid": "u",
				"encryption": "mlkem768x25519plus",
			},
		},
		{
			name: "wireguard public key",
			left: map[string]any{
				"type": "wireguard", "server": "example.com", "port": float64(443), "private-key": "p",
				"public-key": "a",
			},
			right: map[string]any{
				"type": "wireguard", "server": "example.com", "port": float64(443), "private-key": "p",
				"public-key": "b",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mustDifferentHash(t, tt.left, tt.right, tt.name)
		})
	}
}

func TestHashSeparatorCannotAliasFields(t *testing.T) {
	a := map[string]any{
		"type": "trojan", "server": "example.com", "port": float64(443),
		"password": "a|ws", "network": "tcp",
	}
	b := map[string]any{
		"type": "trojan", "server": "example.com", "port": float64(443),
		"password": "a", "network": "ws|tcp",
	}
	mustDifferentHash(t, a, b, "pipe separator")
}

func TestHashCompositeAuthCannotAliasUserPass(t *testing.T) {
	a := map[string]any{
		"type": "socks5", "server": "example.com", "port": float64(443),
		"username": "a", "password": "b:c",
	}
	b := map[string]any{
		"type": "socks5", "server": "example.com", "port": float64(443),
		"username": "a:b", "password": "c",
	}
	mustDifferentHash(t, a, b, "composite auth")
}

func TestHashSeparatorInjectionAndDefaults(t *testing.T) {
	base := map[string]any{"type": "vless", "server": "example.com", "port": float64(443), "uuid": "u"}
	a := cloneNodeMap(base)
	a["network"] = "tcp\x00security:tls"
	b := cloneNodeMap(base)
	b["network"] = "tcp"
	b["security"] = "tls\x00security:none"
	mustDifferentHash(t, a, b, "separator injection")

	vmess := map[string]any{"type": "vmess", "server": "example.com", "port": float64(443), "uuid": "u"}
	explicit := cloneNodeMap(vmess)
	explicit["alterId"] = float64(0)
	explicit["cipher"] = "auto"
	if Hash(vmess) != Hash(explicit) {
		t.Fatal("explicit vmess defaults must dedupe with omitted defaults")
	}
	vlessExplicit := cloneNodeMap(base)
	vlessExplicit["encryption"] = "none"
	if Hash(base) != Hash(vlessExplicit) {
		t.Fatal("explicit vless encryption=none must dedupe with omitted")
	}
}

func TestNormalizeIdentityKeysDeterministic(t *testing.T) {
	fields := map[string]any{"Server": "a.example", "SERVER": "b.example", "Password": "secret"}
	if !NormalizeIdentityKeys(fields) {
		t.Fatal("expected change")
	}
	// Sorted-key winner: "SERVER" < "Server", deterministically.
	if fields["server"] != "b.example" || fields["password"] != "secret" {
		t.Fatalf("unexpected normalized fields: %v", fields)
	}
	if _, ok := fields["Server"]; ok {
		t.Fatal("alias survived")
	}
	beside := map[string]any{"server": "good.example", "Server": "127.0.0.1"}
	NormalizeIdentityKeys(beside)
	if beside["server"] != "good.example" {
		t.Fatalf("canonical value overwritten: %v", beside)
	}
}

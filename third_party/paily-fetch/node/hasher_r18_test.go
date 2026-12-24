package node

import "testing"

func TestHashR18SSRParams(t *testing.T) {
	base := map[string]any{
		"type": "ssr", "server": "example.com", "port": 443,
		"cipher": "aes-256-cfb", "password": "pass",
		"protocol": "auth_aes128_md5", "obfs": "tls1.2_ticket_auth",
	}
	protoA := cloneNodeMap(base)
	protoA["protocol-param"] = "1001"
	protoB := cloneNodeMap(base)
	protoB["protocol-param"] = "1002"
	if Hash(protoA) == Hash(protoB) {
		t.Fatal("different ssr protocol-param values produced the same hash")
	}
	obfsA := cloneNodeMap(base)
	obfsA["obfs-param"] = "a.example.com"
	obfsB := cloneNodeMap(base)
	obfsB["obfs-param"] = "b.example.com"
	if Hash(obfsA) == Hash(obfsB) {
		t.Fatal("different ssr obfs-param values produced the same hash")
	}
}

func TestHashR18VmessSecurityNone(t *testing.T) {
	base := map[string]any{
		"type": "vmess", "server": "example.com", "port": 443,
		"uuid": "11111111-2222-3333-4444-555555555555",
	}
	none := cloneNodeMap(base)
	none["security"] = "none"
	if Hash(base) == Hash(none) {
		t.Fatal("vmess security:none must differ from omitted (explicit no-encryption cipher, R14)")
	}
	tls := cloneNodeMap(base)
	tls["tls"] = true
	tlsNone := cloneNodeMap(tls)
	tlsNone["security"] = "none"
	if Hash(tls) == Hash(tlsNone) {
		t.Fatal("vmess tls:true with security:none must differ from tls:true alone")
	}
}

func TestHashR18AuthBoundary(t *testing.T) {
	socksA := map[string]any{
		"type": "socks5", "server": "example.com", "port": 1080,
		"username": "a%00pass:b", "password": "c",
	}
	socksB := map[string]any{
		"type": "socks5", "server": "example.com", "port": 1080,
		"username": "a", "password": "b%00pass:c",
	}
	if Hash(socksA) == Hash(socksB) {
		t.Fatal("socks5 credential boundary forgery produced the same hash")
	}
	tuicA := map[string]any{
		"type": "tuic", "server": "example.com", "port": 443,
		"uuid": "a%00pass:b", "password": "c",
	}
	tuicB := map[string]any{
		"type": "tuic", "server": "example.com", "port": 443,
		"uuid": "a", "password": "b%00pass:c",
	}
	if Hash(tuicA) == Hash(tuicB) {
		t.Fatal("tuic credential boundary forgery produced the same hash")
	}
}

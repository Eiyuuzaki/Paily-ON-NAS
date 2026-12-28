package links

import (
	"strings"
	"testing"
)

// A clash certificate pin ("fingerprint") must not be silently dropped:
// TLS protocols whose link format cannot carry it are rejected, matching
// sing-box. Hysteria2 carries it as pinSHA256; non-TLS protocols ignore
// the field, also matching sing-box.
func TestEmitLinkCertificatePinPolicy(t *testing.T) {
	const pin = "AA:BB:CC"
	uuid := "00000000-0000-0000-0000-000000000001"
	rejected := []map[string]any{
		{"type": "vless", "server": "exit.example", "port": 443, "uuid": uuid, "tls": true, "fingerprint": pin},
		{"type": "vmess", "server": "exit.example", "port": 443, "uuid": uuid, "tls": true, "fingerprint": pin},
		{"type": "trojan", "server": "exit.example", "port": 443, "password": "CHANGE_ME", "fingerprint": pin},
		{"type": "tuic", "server": "exit.example", "port": 443, "uuid": uuid, "password": "CHANGE_ME", "fingerprint": pin},
		{"type": "anytls", "server": "exit.example", "port": 443, "password": "CHANGE_ME", "fingerprint": pin},
		{"type": "hysteria", "server": "exit.example", "port": 443, "auth-str": "pw", "fingerprint": pin},
		{"type": "http", "server": "exit.example", "port": 443, "tls": true, "fingerprint": pin},
	}
	for _, clash := range rejected {
		if link, ok := emitLink(clash, "n", prefV2rayN); ok {
			t.Fatalf("%s with pin emitted %q, want rejection", clash["type"], link)
		}
	}

	hy2 := map[string]any{"type": "hysteria2", "server": "exit.example", "port": 443, "password": "CHANGE_ME", "fingerprint": pin}
	link, ok := emitLink(hy2, "n", prefV2rayN)
	if !ok || !strings.Contains(link, "pinSHA256=") {
		t.Fatalf("hysteria2 pin must be carried as pinSHA256, got %q ok=%v", link, ok)
	}

	ss := map[string]any{"type": "ss", "server": "exit.example", "port": 443, "cipher": "aes-128-gcm", "password": "CHANGE_ME", "fingerprint": pin}
	if _, ok := emitLink(ss, "n", prefV2rayN); !ok {
		t.Fatal("non-TLS protocol must ignore a stray fingerprint, as sing-box does")
	}

	plain := map[string]any{"type": "vless", "server": "exit.example", "port": 443, "uuid": uuid, "tls": true}
	if _, ok := emitLink(plain, "n", prefV2rayN); !ok {
		t.Fatal("vless without pin must still emit")
	}
}

// The pin gate applies only when TLS is actually in play: a plaintext
// vmess/vless/http node carrying a stray fingerprint still emits,
// while Reality (TLS-family) keeps the rejection.
func TestEmitLinkPinGateOnlyWithTLS(t *testing.T) {
	const pin = "AA:BB:CC"
	uuid := "00000000-0000-0000-0000-000000000001"
	plain := []map[string]any{
		{"type": "vless", "server": "exit.example", "port": 443, "uuid": uuid, "fingerprint": pin},
		{"type": "vless", "server": "exit.example", "port": 443, "uuid": uuid, "tls": false, "fingerprint": pin},
		{"type": "vmess", "server": "exit.example", "port": 443, "uuid": uuid, "fingerprint": pin},
		{"type": "http", "server": "exit.example", "port": 8080, "fingerprint": pin},
	}
	for _, clash := range plain {
		if _, ok := emitLink(clash, "n", prefV2rayN); !ok {
			t.Fatalf("plaintext %s with stray pin dropped, want emit", clash["type"])
		}
	}
	reality := map[string]any{
		"type": "vless", "server": "exit.example", "port": 443, "uuid": uuid,
		"fingerprint":  pin,
		"reality-opts": map[string]any{"public-key": "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"},
	}
	if link, ok := emitLink(reality, "n", prefV2rayN); ok {
		t.Fatalf("reality vless with pin emitted %q, want rejection", link)
	}
}

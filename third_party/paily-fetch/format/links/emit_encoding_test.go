package links

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

func encodingTestNode(ptype, server string) map[string]any {
	return map[string]any{
		"type":        ptype,
		"server":      server,
		"port":        443,
		"cipher":      "aes-128-gcm",
		"password":    "password",
		"uuid":        "123e4567-e89b-42d3-a456-426614174000",
		"username":    "user",
		"private-key": "private",
		"public-key":  "public",
		"key":         "key",
		// Hysteria v1 requires up/down bandwidth (official URI scheme).
		"up":   "10 Mbps",
		"down": "20 Mbps",
	}
}

func encodingTestURL(t *testing.T, m map[string]any) *url.URL {
	t.Helper()
	link, ok := emitLink(m, "test", prefV2rayN)
	if !ok {
		t.Fatal("emitter rejected node")
	}
	u, err := url.Parse(link)
	if err != nil {
		t.Fatalf("parse %q: %v", link, err)
	}
	return u
}

func TestEmitSSRawURLUserinfo(t *testing.T) {
	m := encodingTestNode("ss", "example.com")
	m["password"] = "\xff\xff"
	plain := lStr(m, "cipher") + ":" + lStr(m, "password")
	if !strings.ContainsAny(base64.StdEncoding.EncodeToString([]byte(plain)), "/+=") {
		t.Fatal("fixture must exercise the standard-base64 regression")
	}
	u := encodingTestURL(t, m)
	if u.Hostname() != "example.com" || u.Port() != "443" {
		t.Fatalf("authority = %q, want example.com:443", u.Host)
	}
	userinfo := u.User.String()
	if userinfo == "" || strings.IndexFunc(userinfo, func(r rune) bool {
		return !strings.ContainsRune("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_", r)
	}) >= 0 {
		t.Fatalf("userinfo is not unpadded base64url: %q", userinfo)
	}
	decoded, err := base64.RawURLEncoding.DecodeString(userinfo)
	if err != nil || string(decoded) != plain {
		t.Fatalf("decoded userinfo = %q, %v; want %q", decoded, err, plain)
	}
}

func TestEmitUserinfoRoundTrips(t *testing.T) {
	const user = "my user+name@:/%"
	const pass = "my pass+word@:/%"
	tests := []struct {
		name  string
		ptype string
		field string
		pair  bool
		tls   bool
	}{
		{"trojan", "trojan", "password", false, false},
		{"vless", "vless", "uuid", false, false},
		{"hy2", "hysteria2", "password", false, false},
		{"tuic", "tuic", "uuid", true, false},
		{"socks5", "socks5", "username", true, false},
		{"http", "http", "username", true, false},
		{"https", "http", "username", true, true},
		{"anytls", "anytls", "password", false, false},
		{"mieru", "mieru", "username", true, false},
		{"wg", "wireguard", "private-key", false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := encodingTestNode(tt.ptype, "example.com")
			wantUser := user
			if tt.name == "tuic" {
				// TUIC userinfo is a UUID; malformed UUIDs are rejected
				// (B08-2), so exercise encoding with a valid one.
				wantUser = "123E4567-E89B-42D3-A456-426614174000"
			}
			m[tt.field] = wantUser
			if tt.pair {
				m["password"] = pass
			}
			m["tls"] = tt.tls
			u := encodingTestURL(t, m)
			if u.User == nil || u.User.Username() != wantUser {
				t.Fatalf("userinfo = %v, want username %q", u.User, wantUser)
			}
			got, has := u.User.Password()
			if has != tt.pair || (tt.pair && got != pass) {
				t.Fatalf("password = %q, present %v; want paired %v and %q", got, has, tt.pair, pass)
			}
		})
	}
}

func TestEmitEmptyPasswordHasNoColon(t *testing.T) {
	for _, tls := range []bool{false, true} {
		for _, ptype := range []string{"socks5", "http"} {
			m := encodingTestNode(ptype, "example.com")
			m["password"] = ""
			m["username"] = "my user+@:/%"
			m["tls"] = tls
			if ptype == "socks5" && tls {
				// socks5:// cannot express TLS; the emitter must refuse
				// rather than silently downgrade the transport.
				if _, ok := emitLink(m, "test", prefV2rayN); ok {
					t.Fatalf("socks5 with tls emitted a link")
				}
				continue
			}
			u := encodingTestURL(t, m)
			if u.User.Username() != lStr(m, "username") {
				t.Fatalf("%s username = %q", ptype, u.User.Username())
			}
			if _, ok := u.User.Password(); ok {
				t.Fatalf("%s emitted a password separator: %s", ptype, u.User)
			}
		}
	}
}

func TestEmitServerValidation(t *testing.T) {
	types := []string{
		"ss", "ssr", "vless", "trojan", "hysteria", "hysteria2", "tuic",
		"socks5", "http", "anytls", "mieru", "wireguard", "vmess", "sudoku",
	}
	invalid := []string{
		"", "example.com@evil.example", "example.com/x", "example .com", "example.com#x",
		"example.com?x", `example.com\x`, "example.com%x", "[example.com]", "[::1",
		"example.com:443", "example\t.com", "example\n.com", "example\u00a0.com", "example\x00.com",
	}
	for _, ptype := range types {
		t.Run(ptype, func(t *testing.T) {
			for _, server := range invalid {
				if link, ok := emitLink(encodingTestNode(ptype, server), "test", prefV2rayN); ok || link != "" {
					t.Fatalf("accepted invalid server %q: %q, %v", server, link, ok)
				}
			}
			for _, server := range []string{"2001:db8::1", "[2001:db8::1]"} {
				m := encodingTestNode(ptype, server)
				link, ok := emitLink(m, "test", prefV2rayN)
				if !ok {
					t.Fatalf("rejected IPv6 server %q", server)
				}
				switch ptype {
				case "vmess", "sudoku":
					encoding := base64.StdEncoding
					payload := strings.TrimPrefix(link, ptype+"://")
					field := "add"
					if ptype == "sudoku" {
						encoding = base64.RawURLEncoding
						payload = strings.SplitN(payload, "#", 2)[0]
						field = "h"
					}
					b, err := encoding.DecodeString(payload)
					if err != nil {
						t.Fatalf("decode payload: %v", err)
					}
					var obj map[string]any
					if err := json.Unmarshal(b, &obj); err != nil {
						t.Fatalf("decode JSON: %v", err)
					}
					if obj[field] != "2001:db8::1" {
						t.Fatalf("%s = %v, want bare IPv6", field, obj[field])
					}
				case "ssr":
					b, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(link, "ssr://"))
					if err != nil || !strings.HasPrefix(string(b), "[2001:db8::1]:443:") {
						t.Fatalf("SSR core = %q, %v", b, err)
					}
				default:
					u, err := url.Parse(link)
					if err != nil {
						t.Fatalf("parse %q: %v", link, err)
					}
					want := "[2001:db8::1]:443"
					if ptype == "mieru" {
						want = "[2001:db8::1]"
					}
					if u.Host != want {
						t.Fatalf("authority = %q, want %q", u.Host, want)
					}
				}
			}
		})
	}
}

func TestEmitSSPluginOptions(t *testing.T) {
	m := encodingTestNode("ss", "example.com")
	m["plugin"] = "obfs-local"
	m["plugin-opts"] = map[string]any{
		`a;=\`: `v;=\`,
		"b":    true,
		"c":    float64(443),
		"d":    map[string]any{"z": 2, "a": 1},
		"e":    float64(1.25),
		"f":    int(-7),
		"g":    int64(9),
		"h":    []any{"x", "y"},
	}
	want := `obfs-local;a\;\=\\=v\;\=\\;b=true;c=443;d={"a":1,"z":2};e=1.25;f=-7;g=9;h=["x","y"]`
	first := ""
	for i := 0; i < 20; i++ {
		link, ok := emitLink(m, "test", prefV2rayN)
		if !ok {
			t.Fatal("emitter rejected node")
		}
		if i == 0 {
			first = link
		} else if link != first {
			t.Fatalf("nondeterministic link:\n%s\n%s", first, link)
		}
		u, err := url.Parse(link)
		if err != nil {
			t.Fatalf("parse link: %v", err)
		}
		if got := u.Query().Get("plugin"); got != want {
			t.Fatalf("plugin = %q, want %q", got, want)
		}
	}
}

func TestEmitSSRCore(t *testing.T) {
	m := encodingTestNode("ssr", "2001:db8::1")
	m["protocol"] = "origin"
	m["obfs"] = "plain"
	link, ok := emitLink(m, "test", prefV2rayN)
	if !ok {
		t.Fatal("emitter rejected node")
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(link, "ssr://"))
	if err != nil {
		t.Fatalf("decode SSR: %v", err)
	}
	core := strings.SplitN(string(b), "/?", 2)[0]
	want := "[2001:db8::1]:443:origin:aes-128-gcm:plain:" + base64.RawURLEncoding.EncodeToString([]byte(lStr(m, "password")))
	if core != want {
		t.Fatalf("core = %q, want %q", core, want)
	}
	for _, field := range []string{"protocol", "cipher", "obfs"} {
		t.Run(field, func(t *testing.T) {
			bad := encodingTestNode("ssr", "example.com")
			bad[field] = "bad:field"
			if link, ok := emitLink(bad, "test", prefV2rayN); ok || link != "" {
				t.Fatalf("accepted colon in %s: %q, %v", field, link, ok)
			}
		})
	}
}

package node

import (
	"net/url"
	"testing"
)

// nodeAuth mirrors paily-fetch's node.authField. That function is unexported, so
// this table is the contract: a drift between the two copies makes the same
// upstream node hash differently and silently re-ingests it as a new node.
func TestNodeAuthPerProtocol(t *testing.T) {
	cases := []struct {
		name   string
		fields map[string]any
		want   string
	}{
		{"vmess", map[string]any{"type": "vmess", "uuid": "u-1"}, "u-1"},
		{"vless", map[string]any{"type": "vless", "uuid": "u-2"}, "u-2"},
		{"trojan", map[string]any{"type": "trojan", "password": "CHANGE_ME"}, "CHANGE_ME"},
		{"anytls", map[string]any{"type": "anytls", "password": "CHANGE_ME"}, "CHANGE_ME"},
		{"hysteria2", map[string]any{"type": "hysteria2", "password": "CHANGE_ME"}, "CHANGE_ME"},
		{"tuic with uuid", map[string]any{"type": "tuic", "uuid": "u-3", "password": "CHANGE_ME"}, "u-3:CHANGE_ME"},
		{"tuic v4", map[string]any{"type": "tuic", "password": "CHANGE_ME"}, "CHANGE_ME"},
		{"ss", map[string]any{"type": "ss", "password": "CHANGE_ME"}, "CHANGE_ME"},
		{"wireguard", map[string]any{"type": "wireguard", "private-key": "CHANGE_ME"}, "CHANGE_ME"},
		{"socks5", map[string]any{"type": "socks5", "username": "u-4", "password": "CHANGE_ME"}, "u-4:CHANGE_ME"},
		{"mieru", map[string]any{"type": "mieru", "username": "u-5", "password": "CHANGE_ME"}, "u-5:CHANGE_ME"},
		{"sudoku", map[string]any{"type": "sudoku", "key": "k-2"}, "k-2"},
		{"snell", map[string]any{"type": "snell", "psk": "k-3"}, "k-3"},
		{"unknown protocol", map[string]any{"type": "wireguard2", "private-key": "CHANGE_ME"}, `{"private-key":"CHANGE_ME"}`},
		{"missing credential", map[string]any{"type": "vmess"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := nodeAuth(tc.fields["type"].(string), tc.fields); got != tc.want {
				t.Fatalf("nodeAuth(%v) = %q, want %q", tc.fields["type"], got, tc.want)
			}
		})
	}
}

// Port arrives as whatever encoding/json produced (float64) or as an int when a
// caller builds the map in Go. A string port is not a port.
func TestClashPortEncodings(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want int
	}{
		{"float64", float64(443), 443},
		{"int", 8443, 8443},
		{"int64", int64(2083), 2083},
		{"string", "443", 0},
		{"missing", nil, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fields := map[string]any{}
			if tc.in != nil {
				fields["port"] = tc.in
			}
			if got := clashPort(fields); got != tc.want {
				t.Fatalf("clashPort(%v) = %d, want %d", tc.in, got, tc.want)
			}
		})
	}
}

// The same node republished with a differently-encoded credential must hash the
// same, or every fetch mints a new row and the node never accumulates history.
func TestNodeHashNormalisesCredentialEncoding(t *testing.T) {
	plainValue := "a+b"
	escapedValue := url.QueryEscape(plainValue)
	plain := map[string]any{"type": "trojan", "server": "example.com", "port": float64(443), "password": plainValue}
	encoded := map[string]any{"type": "trojan", "server": "example.com", "port": float64(443), "password": escapedValue}

	if h1, h2 := nodeHash(plain), nodeHash(encoded); h1 != h2 {
		t.Fatalf("credential encoding changed the hash: %s vs %s", h1, h2)
	}
	// A different server must not collapse into the same identity.
	other := map[string]any{"type": "trojan", "server": "other.example.com", "port": float64(443), "password": plainValue}
	if nodeHash(other) == nodeHash(plain) {
		t.Fatal("different servers produced the same hash")
	}
}

func TestUnknownProtocolAuthSerializationIsDeterministic(t *testing.T) {
	a := map[string]any{"type": "other", "username": "alice", "password": "secret"}
	b := map[string]any{"password": "secret", "username": "alice", "type": "other"}
	c := map[string]any{"type": "other", "username": "alice", "password": "different"}
	if nodeAuth("other", a) == "" || nodeAuth("other", a) != nodeAuth("other", b) {
		t.Fatal("unknown protocol auth must be non-empty and independent of map field order")
	}
	if nodeAuth("other", a) == nodeAuth("other", c) {
		t.Fatal("different unknown-protocol credentials produced the same auth value")
	}
}

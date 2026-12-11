package node

import "testing"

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
		{"trojan", map[string]any{"type": "trojan", "password": "p-1"}, "p-1"},
		{"anytls", map[string]any{"type": "anytls", "password": "p-2"}, "p-2"},
		{"hysteria2", map[string]any{"type": "hysteria2", "password": "p-3"}, "p-3"},
		{"tuic with uuid", map[string]any{"type": "tuic", "uuid": "u-3", "password": "p-4"}, "u-3:p-4"},
		{"tuic v4", map[string]any{"type": "tuic", "password": "p-5"}, "p-5"},
		{"ss", map[string]any{"type": "ss", "password": "p-6"}, "p-6"},
		{"wireguard", map[string]any{"type": "wireguard", "private-key": "k-1"}, "k-1"},
		{"socks5", map[string]any{"type": "socks5", "username": "u-4", "password": "p-7"}, "u-4:p-7"},
		{"mieru", map[string]any{"type": "mieru", "username": "u-5", "password": "p-8"}, "u-5:p-8"},
		{"sudoku", map[string]any{"type": "sudoku", "key": "k-2"}, "k-2"},
		{"snell", map[string]any{"type": "snell", "psk": "k-3"}, "k-3"},
		{"unknown protocol", map[string]any{"type": "wireguard2", "private-key": "k-4"}, ""},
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
	plain := map[string]any{"type": "trojan", "server": "example.com", "port": float64(443), "password": "a+b"}
	encoded := map[string]any{"type": "trojan", "server": "example.com", "port": float64(443), "password": "a%2Bb"}

	if h1, h2 := nodeHash(plain), nodeHash(encoded); h1 != h2 {
		t.Fatalf("credential encoding changed the hash: %s vs %s", h1, h2)
	}
	// A different server must not collapse into the same identity.
	other := map[string]any{"type": "trojan", "server": "other.example.com", "port": float64(443), "password": "a+b"}
	if nodeHash(other) == nodeHash(plain) {
		t.Fatal("different servers produced the same hash")
	}
}

package links

import "testing"

func TestEmitHysteriaAuthRepresentation(t *testing.T) {
	const base = "hysteria://proxy.example.com:443?"
	const tail = "downmbps=20&upmbps=10#node"
	tests := []struct {
		name    string
		auth    string
		authStr string
		want    string
	}{
		{name: "non-UTF-8 auth", auth: "/w=="},
		{name: "nonprintable auth", auth: "AA=="},
		{name: "nonprintable auth-str", authStr: "pass\nword"},
		{name: "invalid auth alongside auth-str", auth: "!", authStr: "pw"},
		{name: "padded auth", auth: "cHc=", want: base + "auth=pw&" + tail},
		{name: "raw auth", auth: "cHc", want: base + "auth=pw&" + tail},
		{name: "auth-str precedence", auth: "cHc=", authStr: "a+b", want: base + "auth=a%2Bb&" + tail},
		{name: "no auth", want: base + tail},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clash := map[string]any{"server": "proxy.example.com", "port": 443, "up": 10, "down": 20}
			if tt.auth != "" {
				clash["auth"] = tt.auth
			}
			if tt.authStr != "" {
				clash["auth-str"] = tt.authStr
			}
			got, ok := emitHysteria(clash, "node")
			if got != tt.want || ok != (tt.want != "") {
				t.Fatalf("emitHysteria() = (%q, %t), want (%q, %t)", got, ok, tt.want, tt.want != "")
			}
		})
	}
}

func TestEmitHysteria2PasswordRequired(t *testing.T) {
	clash := map[string]any{"server": "proxy.example.com", "port": 443}
	if got, ok := emitHysteria2(clash, "node", ""); got != "" || ok {
		t.Fatalf("emitHysteria2() without password = (%q, %t), want rejection", got, ok)
	}
	clash["password"] = "pass"
	want := "hy2://pass@proxy.example.com:443?#node"
	if got, ok := emitHysteria2(clash, "node", ""); got != want || !ok {
		t.Fatalf("emitHysteria2() = (%q, %t), want (%q, true)", got, ok, want)
	}
}

func TestEmitTUICCredentials(t *testing.T) {
	const id = "123e4567-e89b-42d3-a456-426614174000"
	tests := []struct {
		name     string
		uuid     string
		password string
		want     string
	}{
		{name: "no password", uuid: id},
		{name: "not a UUID", uuid: "not-a-uuid", password: "pass"},
		{name: "invalid hex", uuid: "123e4567-e89b-42d3-a456-42661417400g", password: "pass"},
		{name: "valid credentials", uuid: id, password: "pass", want: "tuic://" + id + ":pass@proxy.example.com:443?#node"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clash := map[string]any{
				"server":   "proxy.example.com",
				"port":     443,
				"uuid":     tt.uuid,
				"password": tt.password,
			}
			got, ok := emitTUIC(clash, "node")
			if got != tt.want || ok != (tt.want != "") {
				t.Fatalf("emitTUIC() = (%q, %t), want (%q, %t)", got, ok, tt.want, tt.want != "")
			}
		})
	}
}

func TestEmitHTTPSecurityRepresentation(t *testing.T) {
	tests := []struct {
		name   string
		fields map[string]any
		want   string
	}{
		{name: "HTTPS with skip-cert-verify", fields: map[string]any{"tls": true, "skip-cert-verify": true}},
		{name: "HTTPS with different SNI", fields: map[string]any{"tls": true, "sni": "other.example.com"}},
		{name: "HTTPS with SNI and IP server", fields: map[string]any{"tls": true, "server": "192.0.2.1", "sni": "proxy.example.com"}},
		{
			name:   "HTTPS with matching SNI",
			fields: map[string]any{"tls": true, "sni": "PROXY.EXAMPLE.COM"},
			want:   "https://proxy.example.com:443#node",
		},
		{name: "HTTPS with Reality", fields: map[string]any{"tls": true, "reality-opts": map[string]any{"short-id": "01"}}},
		{name: "HTTP with Reality", fields: map[string]any{"reality-opts": map[string]any{"short-id": "01"}}},
		{
			name:   "HTTP ignores TLS-only fields",
			fields: map[string]any{"skip-cert-verify": true, "sni": "other.example.com"},
			want:   "http://proxy.example.com:443#node",
		},
		{name: "plain HTTP", want: "http://proxy.example.com:443#node"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clash := map[string]any{"server": "proxy.example.com", "port": 443}
			for key, value := range tt.fields {
				clash[key] = value
			}
			got, ok := emitHTTP(clash, "node")
			if got != tt.want || ok != (tt.want != "") {
				t.Fatalf("emitHTTP() = (%q, %t), want (%q, %t)", got, ok, tt.want, tt.want != "")
			}
		})
	}
}

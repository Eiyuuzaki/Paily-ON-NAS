package links

import "testing"

func TestEmitHTTPRejectsUnrepresentableFields(t *testing.T) {
	tests := []struct {
		name  string
		clash map[string]any
		ok    bool
	}{
		{
			name: "network ws",
			clash: map[string]any{
				"server":  "example.com",
				"port":    443,
				"network": "ws",
			},
		},
		{
			name: "ech opts enabled",
			clash: map[string]any{
				"server": "example.com",
				"port":   443,
				"ech-opts": map[string]any{
					"enable": true,
				},
			},
		},
		{
			name: "alpn",
			clash: map[string]any{
				"server": "example.com",
				"port":   443,
				"alpn":   []string{"h2"},
			},
		},
		{
			name: "client fingerprint",
			clash: map[string]any{
				"server":             "example.com",
				"port":               443,
				"client-fingerprint": "chrome",
			},
		},
		{
			name: "empty alpn",
			clash: map[string]any{
				"server": "example.com",
				"port":   443,
				"alpn":   []string{},
			},
			ok: true,
		},
		{
			name: "empty client fingerprint",
			clash: map[string]any{
				"server":             "example.com",
				"port":               443,
				"client-fingerprint": "",
			},
			ok: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			link, ok := emitHTTP(tt.clash, "node")
			if ok != tt.ok {
				t.Fatalf("emitHTTP() ok = %v, want %v; link = %q", ok, tt.ok, link)
			}
			if !tt.ok && link != "" {
				t.Fatalf("emitHTTP() link = %q, want empty", link)
			}
		})
	}
}

// R9-06: a legacy top-level ech config must not be silently dropped by
// emitting a plain https:// link.
func TestEmitHTTPRejectsLegacyECH(t *testing.T) {
	link, ok := emitHTTP(map[string]any{
		"server": "example.com",
		"port":   443,
		"tls":    true,
		"ech":    "+/8=",
	}, "legacy-ech")
	if ok || link != "" {
		t.Fatalf("emitHTTP() = (%q, %v), want empty link and false", link, ok)
	}
}

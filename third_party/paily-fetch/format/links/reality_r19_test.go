package links

import "testing"

func TestEmitLinkRealityR19(t *testing.T) {
	tests := []struct {
		name    string
		fields  map[string]any
		reality any
		wantOK  bool
	}{
		{name: "hysteria", fields: map[string]any{"up": 10, "down": 10}, reality: map[string]any{"public-key": "fixture"}, wantOK: false},
		{name: "hysteria", fields: map[string]any{"up": 10, "down": 10}, reality: map[string]any{}, wantOK: true},
		{name: "hysteria2", fields: map[string]any{"password": "CHANGE_ME"}, reality: map[string]any{"public-key": "fixture"}, wantOK: false},
		{name: "hysteria2", fields: map[string]any{"password": "CHANGE_ME"}, reality: map[string]any{}, wantOK: true},
		{name: "tuic", fields: map[string]any{"uuid": "00000000-0000-0000-0000-000000000001", "password": "CHANGE_ME"}, reality: map[string]any{"public-key": "fixture"}, wantOK: false},
		{name: "tuic", fields: map[string]any{"uuid": "00000000-0000-0000-0000-000000000001", "password": "CHANGE_ME"}, reality: map[string]any{}, wantOK: true},
		{name: "anytls", fields: map[string]any{"password": "CHANGE_ME"}, reality: map[string]any{"public-key": "fixture"}, wantOK: false},
		{name: "anytls", fields: map[string]any{"password": "CHANGE_ME"}, reality: map[string]any{}, wantOK: true},
		{name: "vless", fields: map[string]any{"uuid": "00000000-0000-0000-0000-000000000001"}, reality: "x", wantOK: false},
		{name: "vless", fields: map[string]any{"uuid": "00000000-0000-0000-0000-000000000001"}, reality: []any{"x"}, wantOK: false},
		{name: "vless", fields: map[string]any{"uuid": "00000000-0000-0000-0000-000000000001"}, reality: " ", wantOK: true},
		{name: "vmess", fields: map[string]any{"uuid": "00000000-0000-0000-0000-000000000001"}, reality: "x", wantOK: false},
		{name: "vmess", fields: map[string]any{"uuid": "00000000-0000-0000-0000-000000000001"}, reality: []any{"x"}, wantOK: false},
		{name: "vmess", fields: map[string]any{"uuid": "00000000-0000-0000-0000-000000000001"}, reality: " ", wantOK: true},
		{name: "trojan", fields: map[string]any{"password": "CHANGE_ME"}, reality: "x", wantOK: false},
		{name: "trojan", fields: map[string]any{"password": "CHANGE_ME"}, reality: []any{"x"}, wantOK: false},
		{name: "trojan", fields: map[string]any{"password": "CHANGE_ME"}, reality: " ", wantOK: true},
		{name: "socks5", reality: "x", wantOK: false},
		{name: "http", reality: "x", wantOK: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			node := map[string]any{
				"type":   tt.name,
				"server": "example.com",
				"port":   443,
			}
			for key, value := range tt.fields {
				node[key] = value
			}
			node["reality-opts"] = tt.reality

			_, ok := emitLink(node, tt.name, prefV2rayN)
			if ok != tt.wantOK {
				t.Fatalf("emitLink() ok = %v, want %v", ok, tt.wantOK)
			}
		})
	}
}

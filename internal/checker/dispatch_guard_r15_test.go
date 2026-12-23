package checker

import "testing"

func TestPinRawServerBackfillsExistingEmptyHostVariant(t *testing.T) {
	raw := map[string]interface{}{
		"network": "ws",
		"ws-opts": map[string]interface{}{
			"headers": map[string]interface{}{
				"host": []interface{}{" ", ""},
			},
		},
	}

	pinRawServer(raw, "192.0.2.1", "example.com")

	headers := raw["ws-opts"].(map[string]interface{})["headers"].(map[string]interface{})
	if got := headers["host"]; got != "example.com" {
		t.Fatalf("host = %#v, want %q", got, "example.com")
	}
	if _, ok := headers["Host"]; ok {
		t.Fatal("unexpected duplicate Host header")
	}
}

func TestPinRawServerRemovesEmptyHostDuplicateWithValidValue(t *testing.T) {
	raw := map[string]interface{}{
		"network": "ws",
		"ws-opts": map[string]interface{}{
			"headers": map[string]interface{}{
				"Host": []string{"", " edge.example "},
				"host": []interface{}{"\t"},
			},
		},
	}

	pinRawServer(raw, "192.0.2.1", "example.com")

	headers := raw["ws-opts"].(map[string]interface{})["headers"].(map[string]interface{})
	if got := headers["Host"]; got == nil {
		t.Fatal("valid Host header was removed")
	}
	if _, ok := headers["host"]; ok {
		t.Fatal("empty duplicate host header was not removed")
	}
}

func TestPinRawServerKeepsDeterministicValidHostVariant(t *testing.T) {
	tests := []struct {
		name, keep string
		headers    map[string]interface{}
	}{
		{"exact Host preferred", "Host", map[string]interface{}{"host": "other.example", "Host": "edge.example"}},
		{"lexicographic without exact Host", "HOST", map[string]interface{}{"host": "other.example", "HOST": "edge.example"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := map[string]interface{}{"network": "ws", "ws-opts": map[string]interface{}{
				"headers": tt.headers,
			}}
			pinRawServer(raw, "192.0.2.1", "example.com")
			headers := raw["ws-opts"].(map[string]interface{})["headers"].(map[string]interface{})
			if len(headers) != 1 {
				t.Fatalf("headers = %#v, want exactly one entry", headers)
			}
			if _, ok := headers[tt.keep]; !ok {
				t.Fatalf("headers = %#v, want key %q", headers, tt.keep)
			}
		})
	}
}

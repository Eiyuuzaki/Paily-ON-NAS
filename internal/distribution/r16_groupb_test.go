package distribution

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestR16BackendHostDuplicateCaseKeys(t *testing.T) {
	first := backendHost(map[string]any{"Host": "a.example", "host": "b.example"})
	second := backendHost(map[string]any{"host": "b.example", "HOST": "a.example"})
	if first != second {
		t.Fatalf("backendHost results differ for equivalent headers: %q != %q", first, second)
	}
	if !strings.Contains(first, "a.example") || !strings.Contains(first, "b.example") {
		t.Fatalf("backendHost(%q) does not contain both host values", first)
	}

	if got := backendHost(map[string]any{"hOsT": "edge.example"}); got != `["edge.example"]` {
		t.Fatalf("backendHost with one host = %q, want %q", got, `["edge.example"]`)
	}
	if got := backendHost(map[string]any{}); got != "[]" {
		t.Fatalf("backendHost with empty headers = %q, want %q", got, "[]")
	}
	literal := backendHost(map[string]any{"Host": `["a.example","b.example"]`})
	list := backendHost(map[string]any{"Host": []string{"a.example", "b.example"}})
	if literal == list {
		t.Fatalf("backendHost aliases literal host %q with host list %q", literal, list)
	}
	if got := backendHTTPHost(map[string]any{"Host": "a.example", "host": "b.example"}); got != `["a.example","b.example"]` {
		t.Fatalf("backendHTTPHost with duplicate host values = %q", got)
	}
	if got := backendHTTPHost(nil); got != "[]" {
		t.Fatalf("backendHTTPHost(nil) = %q, want %q", got, "[]")
	}
}

func TestR16EntryBackendIdentityWSUpgrade(t *testing.T) {
	absent := transportBackendEntry(t, "ws", map[string]any{"path": "/a"}, 443)
	explicitFalse := transportBackendEntry(t, "ws", map[string]any{"path": "/a", "v2ray-http-upgrade": false}, 443)
	enabled := transportBackendEntry(t, "ws", map[string]any{"path": "/a", "v2ray-http-upgrade": true}, 443)

	if got, want := entryBackendIdentity(absent), entryBackendIdentity(explicitFalse); got != want {
		t.Fatalf("absent and false WS upgrade identities differ: %q != %q", got, want)
	}
	if got, want := entryBackendIdentity(enabled), entryBackendIdentity(absent); got == want {
		t.Fatalf("enabled and absent WS upgrade identities are equal: %q", got)
	}
}

func TestR16CFPortVariantsHTTPSOnly(t *testing.T) {
	got := cfPortVariants(map[string]string{"dist_cf_port_variants": "80,8443,2053,8080"})
	want := []int{8443, 2053}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("cfPortVariants() = %v, want %v", got, want)
	}
}

func TestR16WARPValidationCacheAlternatingAndRegion(t *testing.T) {
	resetWARPValidationCache()

	config := warpConfig{
		Server:     "162.159.198.1",
		Port:       443,
		PrivateKey: "MHcCAQEEIGh1tdfFW7GlS39wCwt0LewgL+YyISHBGmN8Lw1jF++YoAoGCCqGSM49AwEHoUQDQgAEbXicQL0rZGNGp6sjWFpYb1pla1MULLwZJctTu8/qhNr0SFVIPARmA5A7gNzrpxO2VRyQLlM21GqZSr30tbLJKg==",
		PublicKey:  "MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEbXicQL0rZGNGp6sjWFpYb1pla1MULLwZJctTu8/qhNr0SFVIPARmA5A7gNzrpxO2VRyQLlM21GqZSr30tbLJKg==",
		IP:         "100.64.0.2/32",
		Network:    "h3",
		MTU:        1280,
		Name:       "WARP",
	}
	marshalConfig := func(cfg warpConfig) string {
		t.Helper()
		data, err := json.Marshal(cfg)
		if err != nil {
			t.Fatalf("marshal WARP config: %v", err)
		}
		return string(data)
	}
	load := func(cfg warpConfig) {
		t.Helper()
		if got := loadWARPNode(map[string]string{"warp_enabled": "1", "warp_config": marshalConfig(cfg)}); got == nil {
			t.Fatal("loadWARPNode returned nil")
		}
	}

	load(config)
	if got := warpValidateCalls.Load(); got != 1 {
		t.Fatalf("validation calls after first load = %d, want 1", got)
	}

	configB := config
	configB.MTU = 1281
	load(configB)
	if got := warpValidateCalls.Load(); got != 2 {
		t.Fatalf("validation calls after second config = %d, want 2", got)
	}

	load(config)
	if got := warpValidateCalls.Load(); got != 2 {
		t.Fatalf("validation calls after cached config = %d, want 2", got)
	}

	config.Region = "SG"
	load(config)
	if got := warpValidateCalls.Load(); got != 2 {
		t.Fatalf("validation calls after Region-only change = %d, want 2", got)
	}

	config.Name = "WARP changed"
	load(config)
	if got := warpValidateCalls.Load(); got != 2 {
		t.Fatalf("validation calls after Name-only change = %d, want 2", got)
	}
}

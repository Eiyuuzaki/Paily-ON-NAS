package distribution

import (
	"crypto/sha256"
	"encoding/json"
	"strings"
	"testing"
)

// resetWARPValidationCache clears the verdict cache and counter for tests.
func resetWARPValidationCache() {
	warpValidationCache.Lock()
	warpValidationCache.lastHash = [sha256.Size]byte{}
	warpValidationCache.lastVerdict = false
	warpValidationCache.hasEntry = false
	warpValidationCache.Unlock()
	warpValidateCalls.Store(0)
}

// Cross-review M1: Validate constructs a gVisor stack per call, so an
// unchanged config must validate once, not once per distribution request.
func TestLoadWARPNodeValidatesOncePerConfig(t *testing.T) {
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
	configJSON, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{
		"warp_enabled": "1",
		"warp_config":  string(configJSON),
	}

	if n := loadWARPNode(values); n == nil {
		t.Fatal("first loadWARPNode call returned nil")
	}
	if got := warpValidateCalls.Load(); got != 1 {
		t.Fatalf("validation calls after first load = %d, want 1", got)
	}

	if n := loadWARPNode(values); n == nil {
		t.Fatal("second loadWARPNode call returned nil")
	}
	if got := warpValidateCalls.Load(); got != 1 {
		t.Fatalf("validation calls after second load = %d, want 1", got)
	}

	config.Name = "WARP changed"
	configJSON, err = json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	values["warp_config"] = string(configJSON)

	if n := loadWARPNode(values); n == nil {
		t.Fatal("loadWARPNode call with changed config returned nil")
	}
	if got := warpValidateCalls.Load(); got != 2 {
		t.Fatalf("validation calls after changed config = %d, want 2", got)
	}
}

func TestLoadWARPNodeMasque(t *testing.T) {
	values := map[string]string{
		"warp_enabled": "1",
		// Throwaway EC keypair generated for this fixture only: since
		// audit 4-6 loadWARPNode runs the full mihomo parse, so the keys
		// must be structurally real (SEC1 EC private key, SPKI
		// public key), not placeholders.
		"warp_config": `{
			"server":"162.159.198.1","port":443,
			"private-key":"MHcCAQEEIGh1tdfFW7GlS39wCwt0LewgL+YyISHBGmN8Lw1jF++YoAoGCCqGSM49AwEHoUQDQgAEbXicQL0rZGNGp6sjWFpYb1pla1MULLwZJctTu8/qhNr0SFVIPARmA5A7gNzrpxO2VRyQLlM21GqZSr30tbLJKg==","public-key":"MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEbXicQL0rZGNGp6sjWFpYb1pla1MULLwZJctTu8/qhNr0SFVIPARmA5A7gNzrpxO2VRyQLlM21GqZSr30tbLJKg==",
			"ip":"100.64.0.2/32","uri":"https://cloudflareaccess.com",
			"sni":"gw-c-us-isp.example.com","network":"h3",
			"congestion-controller":"bbr","ip-stack":"gvisor",
			"mtu":1280,"name":"WARP-MASQUE","region":"US"
		}`,
	}

	n := loadWARPNode(values)
	if n == nil {
		t.Fatal("loadWARPNode returned nil")
	}
	m := n.ClashMap()
	if got := m["type"]; got != "masque" {
		t.Fatalf("type = %v, want masque", got)
	}
	if got := m["network"]; got != "h3" {
		t.Fatalf("network = %v, want h3", got)
	}
	if got := m["private-key"]; got != "MHcCAQEEIGh1tdfFW7GlS39wCwt0LewgL+YyISHBGmN8Lw1jF++YoAoGCCqGSM49AwEHoUQDQgAEbXicQL0rZGNGp6sjWFpYb1pla1MULLwZJctTu8/qhNr0SFVIPARmA5A7gNzrpxO2VRyQLlM21GqZSr30tbLJKg==" {
		t.Fatalf("stored private key mismatch: %v", got)
	}
	if got := m["ip"]; got != "100.64.0.2/32" {
		t.Fatalf("ip = %v, want /32 prefix", got)
	}
	stack, ok := m["ip-stack"].(map[string]any)
	if !ok || stack["mode"] != "gvisor" {
		t.Fatalf("ip-stack = %v, want {mode: gvisor}", m["ip-stack"])
	}
}

func TestLoadWARPNodeDisabledAndIncomplete(t *testing.T) {
	full := `{"server":"162.159.198.1","port":443,"private-key":"CHANGE_ME","public-key":"P","ip":"100.64.0.2/32"}`
	if n := loadWARPNode(map[string]string{"warp_enabled": "0", "warp_config": full}); n != nil {
		t.Fatal("disabled WARP still emitted")
	}
	if n := loadWARPNode(map[string]string{"warp_enabled": "1", "warp_config": strings.Replace(full, `"port":443`, `"port":0`, 1)}); n != nil {
		t.Fatal("incomplete WARP still emitted")
	}
}

func TestWARPRegionFallback(t *testing.T) {
	if got := warpRegion(map[string]string{"warp_config": `{"region":""}`}); got != "US" {
		t.Fatalf("region fallback = %q, want US", got)
	}
	if got := warpRegion(map[string]string{"warp_config": `{"region":"SG"}`}); got != "SG" {
		t.Fatalf("region = %q, want SG", got)
	}
}

// Audit 4-6: semantically invalid WARP parameters are rejected before a
// node is built, not rendered into a subscription entry that cannot dial.
func TestValidWARPEndpointRejectsBadParams(t *testing.T) {
	base := warpConfig{
		Server: "162.159.198.1", Port: 443,
		PrivateKey: "k", PublicKey: "p",
		IP: "100.64.0.2/32", Network: "h3", MTU: 1280,
	}
	if !validWARPEndpoint(base) {
		t.Fatal("baseline config must be valid")
	}
	bad := []struct {
		name   string
		mutate func(*warpConfig)
	}{
		{"bare ip", func(c *warpConfig) { c.IP = "100.64.0.2" }},
		{"wide prefix", func(c *warpConfig) { c.IP = "100.64.0.0/24" }},
		{"mtu too large", func(c *warpConfig) { c.MTU = 9000 }},
		{"bad network", func(c *warpConfig) { c.Network = "udp" }},
		{"bad congestion", func(c *warpConfig) { c.Congestion = "reno" }},
		{"bad ip-stack", func(c *warpConfig) { c.IPStack = "tun" }},
		{"blank server", func(c *warpConfig) { c.Server = "  " }},
	}
	for _, tc := range bad {
		c := base
		tc.mutate(&c)
		if validWARPEndpoint(c) {
			t.Fatalf("%s: accepted, want rejected", tc.name)
		}
	}
	v6 := base
	v6.IP = "2606:4700:102::2/128"
	if !validWARPEndpoint(v6) {
		t.Fatal("IPv6 /128 must be valid")
	}
}

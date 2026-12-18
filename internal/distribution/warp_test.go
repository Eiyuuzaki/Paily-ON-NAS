package distribution

import (
	"strings"
	"testing"
)

func TestLoadWARPNodeMasque(t *testing.T) {
	values := map[string]string{
		"warp_enabled": "1",
		"warp_config": `{
			"server":"162.159.198.1","port":443,
			"private-key":"CHANGE_ME","public-key":"PUB",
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
	if got := m["private-key"]; got != "CHANGE_ME" {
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

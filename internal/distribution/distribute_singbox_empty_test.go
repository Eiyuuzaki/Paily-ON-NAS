package distribution

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
)

func singboxRejectedSSREntry(t *testing.T) *cache.NodeCacheEntry {
	t.Helper()

	entry := bucketEntry(t, "ssr-HK-01", "93.184.216.11", false, 0.95)
	n, err := node.New(map[string]any{
		"name":     "ssr-HK-01",
		"type":     "ssr",
		"server":   "93.184.216.11",
		"port":     443,
		"cipher":   "aes-128-gcm",
		"password": "fixture-password",
		"protocol": "origin",
		"obfs":     "plain",
	})
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}
	raw, err := json.Marshal(n.ClashMap())
	if err != nil {
		t.Fatalf("marshal SSR node: %v", err)
	}

	entry.ProxyNode = n
	entry.Raw = string(raw)
	entry.Protocol = "ssr"
	return entry
}

func TestDistributeSingboxReturnsErrorWhenEverySelectedNodeIsRejected(t *testing.T) {
	entry := singboxRejectedSSREntry(t)
	h, _ := newDistributionE2EHandler(t, []*cache.NodeCacheEntry{entry})

	w := distributeE2ERequest(h, "singbox")
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, body = %s; want %d", w.Code, w.Body.String(), http.StatusInternalServerError)
	}
}

func TestDistributeSingboxDoesNotPublishRejectedSelection(t *testing.T) {
	entry := singboxRejectedSSREntry(t)
	h, fake := newDistributionE2EHandler(t, []*cache.NodeCacheEntry{entry})

	w := distributeE2ERequest(h, "singbox")
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, body = %s; want %d", w.Code, w.Body.String(), http.StatusInternalServerError)
	}
	// A failed render must not publish its selection: the served set
	// drives checker speed coverage (B2-S3).
	if len(fake.served) != 0 {
		t.Fatalf("served set = %v, want empty after render failure", fake.served)
	}
}

func TestDistributeSingboxWARPDoesNotMaskEmptyOutput(t *testing.T) {
	resetWARPValidationCache()
	t.Cleanup(resetWARPValidationCache)

	entry := singboxRejectedSSREntry(t)
	h, _ := newDistributionE2EHandler(t, []*cache.NodeCacheEntry{entry})

	warp := warpConfig{
		Server:     "93.184.216.1",
		Port:       443,
		PrivateKey: "MHcCAQEEIGh1tdfFW7GlS39wCwt0LewgL+YyISHBGmN8Lw1jF++YoAoGCCqGSM49AwEHoUQDQgAEbXicQL0rZGNGp6sjWFpYb1pla1MULLwZJctTu8/qhNr0SFVIPARmA5A7gNzrpxO2VRyQLlM21GqZSr30tbLJKg==",
		PublicKey:  "MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEbXicQL0rZGNGp6sjWFpYb1pla1MULLwZJctTu8/qhNr0SFVIPARmA5A7gNzrpxO2VRyQLlM21GqZSr30tbLJKg==",
		IP:         "93.184.216.2/32",
		Network:    "h3",
		MTU:        1280,
		Name:       "WARP",
	}
	warpJSON, err := json.Marshal(warp)
	if err != nil {
		t.Fatalf("marshal WARP config: %v", err)
	}
	h.cfgValues["warp_enabled"] = "1"
	h.cfgValues["warp_config"] = string(warpJSON)

	w := distributeE2ERequest(h, "singbox")
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, body = %s; want %d", w.Code, w.Body.String(), http.StatusInternalServerError)
	}
}

func TestDistributeClashIncludesWARPWithSSRSelection(t *testing.T) {
	resetWARPValidationCache()
	t.Cleanup(resetWARPValidationCache)

	entry := singboxRejectedSSREntry(t)
	h, _ := newDistributionE2EHandler(t, []*cache.NodeCacheEntry{entry})

	warp := warpConfig{
		Server:     "93.184.216.1",
		Port:       443,
		PrivateKey: "MHcCAQEEIGh1tdfFW7GlS39wCwt0LewgL+YyISHBGmN8Lw1jF++YoAoGCCqGSM49AwEHoUQDQgAEbXicQL0rZGNGp6sjWFpYb1pla1MULLwZJctTu8/qhNr0SFVIPARmA5A7gNzrpxO2VRyQLlM21GqZSr30tbLJKg==",
		PublicKey:  "MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEbXicQL0rZGNGp6sjWFpYb1pla1MULLwZJctTu8/qhNr0SFVIPARmA5A7gNzrpxO2VRyQLlM21GqZSr30tbLJKg==",
		IP:         "93.184.216.2/32",
		Network:    "h3",
		MTU:        1280,
		Name:       "WARP",
	}
	warpJSON, err := json.Marshal(warp)
	if err != nil {
		t.Fatalf("marshal WARP config: %v", err)
	}
	h.cfgValues["warp_enabled"] = "1"
	h.cfgValues["warp_config"] = string(warpJSON)

	w := distributeE2ERequest(h, "clash")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s; want %d", w.Code, w.Body.String(), http.StatusOK)
	}
	if !strings.Contains(w.Body.String(), "WARP") {
		t.Fatalf("response has no WARP entry: %s", w.Body.String())
	}
}

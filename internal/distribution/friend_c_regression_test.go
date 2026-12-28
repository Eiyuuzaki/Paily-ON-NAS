package distribution

import (
	"crypto/sha256"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
	"github.com/gin-gonic/gin"
)

func friendCDistributeRequest(h *Handler, format string, params api.DistributeParams) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/", nil)
	h.Distribute(c, api.DistributeParamsFormat(format), params)
	return w
}

func friendCEnableWARP(t *testing.T, h *Handler, region string) {
	t.Helper()
	resetWARPValidationCache()
	t.Cleanup(resetWARPValidationCache)

	cfg := warpConfig{
		Server:     "162.159.198.1",
		Port:       443,
		PrivateKey: "REPLACE_WITH_YOUR_KEY",
		PublicKey:  "REPLACE_WITH_YOUR_KEY",
		IP:         "100.64.0.2/32",
		Network:    "h3",
		MTU:        1280,
		Name:       "WARP",
		Region:     region,
	}
	seed := cfg
	seed.Name = ""
	seed.Region = ""
	encoded, err := json.Marshal(seed)
	if err != nil {
		t.Fatalf("marshal WARP validation seed: %v", err)
	}
	warpValidationCache.Lock()
	if warpValidationCache.entries == nil {
		warpValidationCache.entries = make(map[[sha256.Size]byte]bool)
	}
	warpValidationCache.entries[sha256.Sum256(encoded)] = true
	warpValidationCache.Unlock()

	cfgJSON, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal WARP config: %v", err)
	}
	h.cfgValues["warp_enabled"] = "1"
	h.cfgValues["warp_config"] = string(cfgJSON)
}

func TestSingboxDistMaxNodesCountsRenderedEntries(t *testing.T) {
	entries := []*cache.NodeCacheEntry{
		singboxRejectedSSREntry(t),
		bucketEntry(t, "HK-01", "93.184.216.11", false, 0.90),
		bucketEntry(t, "HK-02", "93.184.216.12", false, 0.89),
	}
	h, _ := newDistributionE2EHandler(t, entries)
	h.cfgValues["dist_max_nodes"] = "1"

	w := friendCDistributeRequest(h, "singbox", api.DistributeParams{})
	if w.Code != 200 || !strings.Contains(w.Body.String(), "93.184.216.11") || strings.Contains(w.Body.String(), "93.184.216.12") {
		t.Fatalf("singbox response = %d, %q; want only first accepted node", w.Code, w.Body.String())
	}
}

func TestSingboxDistMaxNodesAllRejectedReturnsError(t *testing.T) {
	h, _ := newDistributionE2EHandler(t, []*cache.NodeCacheEntry{singboxRejectedSSREntry(t)})
	h.cfgValues["dist_max_nodes"] = "1"

	w := friendCDistributeRequest(h, "singbox", api.DistributeParams{})
	if w.Code != 500 {
		t.Fatalf("status = %d, want 500; body: %q", w.Code, w.Body.String())
	}
}

func TestWARPEligibilityRegression(t *testing.T) {
	regionJP := "JP"
	regionUS := "US"
	selectMode := api.DistributeParamsFilterMode("select")
	markMode := api.DistributeParamsFilterMode("mark")

	tests := []struct {
		name     string
		entries  func(t *testing.T) []*cache.NodeCacheEntry
		region   *string
		unlock   *string
		mode     *api.DistributeParamsFilterMode
		maxNodes string
		format   string
		want     string
		notWant  string
	}{
		{
			name: "region mismatch does not use WARP",
			entries: func(t *testing.T) []*cache.NodeCacheEntry {
				e := bucketEntry(t, "HK-01", "93.184.216.11", false, 0.90)
				e.Region = "JP"
				return []*cache.NodeCacheEntry{e}
			},
			region: &regionJP, format: "clash", want: "93.184.216.11", notWant: "masque",
		},
		{
			name: "matching region uses WARP",
			entries: func(t *testing.T) []*cache.NodeCacheEntry {
				return []*cache.NodeCacheEntry{bucketEntry(t, "HK-01", "93.184.216.11", false, 0.90)}
			},
			region: &regionUS, format: "clash", want: "masque",
		},
		{
			name:    "empty output and region mismatch does not use WARP",
			entries: func(t *testing.T) []*cache.NodeCacheEntry { return nil },
			region:  &regionJP, format: "singbox", notWant: "masque",
		},
		{
			name: "select unlock filter does not use WARP",
			entries: func(t *testing.T) []*cache.NodeCacheEntry {
				e := bucketEntry(t, "HK-01", "93.184.216.11", false, 0.90)
				e.StreamingResult = map[string]bool{"netflix": true}
				return []*cache.NodeCacheEntry{e}
			},
			unlock: friendCStrPtr("netflix"), mode: &selectMode, format: "clash", want: "93.184.216.11", notWant: "masque",
		},
		{
			name: "mark unlock filter does not use WARP",
			entries: func(t *testing.T) []*cache.NodeCacheEntry {
				e := bucketEntry(t, "HK-01", "93.184.216.11", false, 0.90)
				e.StreamingResult = map[string]bool{"netflix": true}
				return []*cache.NodeCacheEntry{e}
			},
			unlock: friendCStrPtr("netflix"), mode: &markMode, format: "clash", want: "93.184.216.11", notWant: "masque",
		},
		{
			name: "unfiltered request uses WARP",
			entries: func(t *testing.T) []*cache.NodeCacheEntry {
				return []*cache.NodeCacheEntry{bucketEntry(t, "HK-01", "93.184.216.11", false, 0.90)}
			},
			format: "clash", want: "masque",
		},
		{
			name: "node cap disables WARP",
			entries: func(t *testing.T) []*cache.NodeCacheEntry {
				return []*cache.NodeCacheEntry{bucketEntry(t, "HK-01", "93.184.216.11", false, 0.90)}
			},
			maxNodes: "1", format: "clash", want: "93.184.216.11", notWant: "masque",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, _ := newDistributionE2EHandler(t, tt.entries(t))
			friendCEnableWARP(t, h, "US")
			if tt.maxNodes != "" {
				h.cfgValues["dist_max_nodes"] = tt.maxNodes
			}
			params := api.DistributeParams{Region: tt.region, FilterUnlock: tt.unlock, FilterMode: tt.mode}
			w := friendCDistributeRequest(h, tt.format, params)
			if w.Code != 200 || (tt.want != "" && !strings.Contains(w.Body.String(), tt.want)) || (tt.notWant != "" && strings.Contains(w.Body.String(), tt.notWant)) {
				t.Fatalf("response = %d, %q; want contains %q and not %q", w.Code, w.Body.String(), tt.want, tt.notWant)
			}
		})
	}
}

func friendCStrPtr(s string) *string { return &s }

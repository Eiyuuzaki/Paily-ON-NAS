package distribution

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	clashformat "github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/format/clash"
	"github.com/google/uuid"
)

func allECHRenderFailureHandler(t *testing.T, warp bool) *Handler {
	t.Helper()

	entry := bucketEntry(t, "HK-ECH-01", "93.184.216.11", false, 0.95)
	raw := entry.ProxyNode.ClashMap()
	raw["network"] = "ws"
	raw["ws-opts"] = map[string]any{"path": "/ws"}
	raw["servername"] = "example.com"
	raw["x-unmarshalable"] = func() {}

	h, _ := newDistributionE2EHandler(t, []*cache.NodeCacheEntry{entry})
	if err := h.db.AutoMigrate(&model.NodeInitialCheck{}, &model.NodeDeepCheck{}); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	runID := uuid.New()
	assessment := map[string]any{
		"version":        1,
		"decision":       "required",
		"raw_sha256":     "x",
		"probe_url":      "https://www.google.com/generate_204",
		"plain_attempts": 2,
		"plain_success":  0,
		"ech_attempts":   2,
		"ech_success":    2,
		"config":         base64.StdEncoding.EncodeToString(buildECHConfigList("example.com")),
		"checked_at":     now.Format(time.RFC3339),
	}
	metadata, err := json.Marshal(map[string]any{"ech_assessment": assessment})
	if err != nil {
		t.Fatalf("marshal ECH metadata: %v", err)
	}
	if err := h.db.Create(&model.NodeInitialCheck{
		NodeID:     entry.ID,
		CheckRunID: runID,
		CheckerTag: "local",
		CheckedAt:  now,
		LatencyMs:  10,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := h.db.Create(&model.NodeDeepCheck{
		NodeID:       entry.ID,
		CheckRunID:   runID,
		CheckerTag:   "local",
		CheckedAt:    now,
		AvgLatencyMs: 10,
		Source:       "direct",
		Metadata:     string(metadata),
	}).Error; err != nil {
		t.Fatal(err)
	}

	if warp {
		cfg := warpConfig{
			Server:     "162.159.198.1",
			Port:       443,
			PrivateKey: "MHcCAQEEIGh1tdfFW7GlS39wCwt0LewgL+YyISHBGmN8Lw1jF++YoAoGCCqGSM49AwEHoUQDQgAEbXicQL0rZGNGp6sjWFpYb1pla1MULLwZJctTu8/qhNr0SFVIPARmA5A7gNzrpxO2VRyQLlM21GqZSr30tbLJKg==",
			PublicKey:  "MFkwEwYHKoZIzj0DAQcDQgAEbXicQL0rZGNGp6sjWFpYb1pla1MULLwZJctTu8/qhNr0SFVIPARmA5A7gNzrpxO2VRyQLlM21GqZSr30tbLJKg==",
			IP:         "100.64.0.2/32",
			Network:    "h3",
			MTU:        1280,
			Name:       "WARP",
		}
		warpJSON, err := json.Marshal(cfg)
		if err != nil {
			t.Fatalf("marshal WARP config: %v", err)
		}
		h.cfgValues["warp_enabled"] = "1"
		h.cfgValues["warp_config"] = string(warpJSON)

		// Seed the validation verdict because mihomo ParseProxy's verdict is
		// timing/global-state dependent here; validation itself has
		// dedicated tests.
		seed := cfg
		seed.Name = ""
		seed.Region = ""
		encoded, err := json.Marshal(seed)
		if err != nil {
			t.Fatalf("marshal WARP validation seed: %v", err)
		}
		hash := sha256.Sum256(encoded)
		warpValidationCache.Lock()
		if warpValidationCache.entries == nil {
			warpValidationCache.entries = make(map[[sha256.Size]byte]bool)
		}
		warpValidationCache.entries[hash] = true
		warpValidationCache.Unlock()
		if loadWARPNode(h.cfgValues) == nil {
			t.Fatal("loadWARPNode returned nil")
		}
		gen := &clashformat.Generator{}
		pushWARP(h.cfgValues, map[string]struct{}{}, gen)
		if gen.EntryCount() != 1 {
			t.Fatalf("WARP entry count = %d, want 1", gen.EntryCount())
		}
	}
	return h
}

func TestDistributeECHRenderFailureWARPFallback(t *testing.T) {
	tests := []struct {
		name   string
		format string
		warp   bool
		status int
		body   string
	}{
		{name: "clash warp", format: "clash", warp: true, status: http.StatusOK, body: "WARP"},
		{name: "singbox warp", format: "singbox", warp: true, status: http.StatusInternalServerError},
		{name: "clash disabled", format: "clash", warp: false, status: http.StatusInternalServerError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetWARPValidationCache()
			t.Cleanup(resetWARPValidationCache)

			h := allECHRenderFailureHandler(t, tt.warp)
			w := distributeE2ERequest(h, tt.format)
			if w.Code != tt.status {
				t.Fatalf("status = %d, body = %s; want %d", w.Code, w.Body.String(), tt.status)
			}
			if tt.body != "" && !strings.Contains(w.Body.String(), tt.body) {
				t.Fatalf("response has no %q entry: %s", tt.body, w.Body.String())
			}
		})
	}
}

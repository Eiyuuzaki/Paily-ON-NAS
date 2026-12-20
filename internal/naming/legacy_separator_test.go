package naming

import (
	"context"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
)

func TestRenderLegacySeparatorNormalization(t *testing.T) {
	n, err := node.New(map[string]any{
		"name": "sample", "type": "vless", "server": "sample.example",
		"port": 443, "uuid": "00000000-0000-0000-0000-000000000001",
		"tls": true,
	})
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}
	entry := &cache.NodeCacheEntry{
		ProxyNode: n,
		Region:    "HK",
		Server:    "sample.example",
		Protocol:  "vless",
		Score:     0,
		Alive:     true,
	}

	for _, tpl := range []string{legacyDefaultTemplate, defaultTemplate} {
		cfg := &NameConfig{
			GradeS: 0.85, GradeA: 0.78, GradeB: 0.60, GradeC: 0.35,
			Template: tpl,
		}
		got := Render(context.Background(), entry, 1, "GPT", "mark", "common", cfg)
		if strings.Contains(got, "·") || strings.Contains(got, "  ") {
			t.Fatalf("Render(%q) = %q, want no separator or double spaces", tpl, got)
		}
		if tpl == legacyDefaultTemplate && (!strings.HasPrefix(got, "[GPT] ") || !strings.HasSuffix(got, "HK 01")) {
			t.Fatalf("Render(legacy default) = %q, want [GPT] prefix and HK 01 suffix", got)
		}
		// The legacy assertions pin the Replace("]  · ", "] ", 1) branch: without
		// it the render is "[GPT]  · 🇭🇰HK 01", which the separator and
		// double-space checks above reject.
	}
}

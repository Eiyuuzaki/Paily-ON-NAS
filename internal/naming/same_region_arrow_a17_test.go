package naming

import (
	"context"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
)

func TestRenderSameRegionAllOmitsArrowAndUsesDisplayName(t *testing.T) {
	entry := newA17NamingEntry(t, "", "sample.example")

	got := Render(context.Background(), entry, 1, "GPT", "mark", "all", newA17NameConfig())

	if strings.Contains(got, "→") {
		t.Fatalf("Render(all) = %q, want no cross-region arrow", got)
	}
	if !strings.Contains(got, "Hong Kong") {
		t.Fatalf("Render(all) = %q, want Hong Kong display name", got)
	}
}

func TestRenderSameRegionCommonOmitsArrow(t *testing.T) {
	entry := newA17NamingEntry(t, "", "sample.example")

	got := Render(context.Background(), entry, 1, "GPT", "mark", "common", newA17NameConfig())

	if strings.Contains(got, "→") {
		t.Fatalf("Render(common) = %q, want no cross-region arrow", got)
	}
}

func TestRenderCrossRegionAllIncludesArrow(t *testing.T) {
	// A CF entry IP in the HK colo with a JP egress is a genuine
	// cross-region relay: the arrow must survive the A17 fix.
	entry := newA17NamingEntry(t, `{"name":"CF-JP-1","server":"104.16.146.186"}`, "104.16.146.186")
	entry.Region = "JP"

	got := Render(context.Background(), entry, 1, "GPT", "mark", "all", newA17NameConfig())

	if !strings.Contains(got, "→") {
		t.Fatalf("Render(all) = %q, want cross-region arrow", got)
	}
}

func newA17NamingEntry(t *testing.T, raw string, server string) *cache.NodeCacheEntry {
	t.Helper()

	n, err := node.New(map[string]any{
		"name":   "sample",
		"type":   "vless",
		"server": server,
		"port":   443,
		"uuid":   "00000000-0000-0000-0000-000000000001",
		"tls":    true,
	})
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}

	return &cache.NodeCacheEntry{
		ProxyNode: n,
		Raw:       raw,
		Region:    "HK",
		Server:    server,
		Protocol:  "vless",
		Score:     0,
		Alive:     true,
	}
}

func newA17NameConfig() *NameConfig {
	return &NameConfig{
		GradeS:   0.85,
		GradeA:   0.78,
		GradeB:   0.60,
		GradeC:   0.35,
		Template: defaultTemplate,
	}
}

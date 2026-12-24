package links

import (
	"net/url"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/internal/format"
)

func TestHysteria2BandwidthValidation(t *testing.T) {
	base := map[string]any{
		"type": "hysteria2", "server": "edge.example", "port": 443, "password": "secret",
	}
	for _, value := range []any{"fast", "NaN", "-5", "0", 0, -5} {
		clash := map[string]any{}
		for k, v := range base {
			clash[k] = v
		}
		clash["up"] = value
		if _, ok := emitHysteria2(clash, "edge", prefV2rayN); ok {
			t.Errorf("emitHysteria2 accepted up=%v", value)
		}
	}

	clash := map[string]any{}
	for k, v := range base {
		clash[k] = v
	}
	clash["up"] = "50 Mbps"
	link, ok := emitHysteria2(clash, "edge", prefV2rayN)
	if !ok {
		t.Fatal("emitHysteria2 rejected valid bandwidth")
	}
	u, err := url.Parse(link)
	if err != nil || u.Query().Get("up") != "50" {
		t.Fatalf("link %q has unexpected up parameter", link)
	}
}

func TestGeneratorConfigValidation(t *testing.T) {
	for _, cfg := range []string{`{"default":"subconvertor"}`, `null`} {
		if _, err := new(Generator).Generate(format.FormatConfig(cfg)); err == nil {
			t.Errorf("Generate accepted config %s", cfg)
		}
	}
	for _, cfg := range []string{`{"default":"subconverter"}`, `{}`} {
		if out, err := new(Generator).Generate(format.FormatConfig(cfg)); err != nil || len(out) != 0 {
			t.Errorf("Generate(%s) = %q, %v", cfg, out, err)
		}
	}
	if _, err := new(Generator).Generate(format.FormatConfig(`{"default":"unknown"}`)); err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Fatal("Generate did not report invalid preference")
	}
}

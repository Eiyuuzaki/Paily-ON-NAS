package singbox

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/internal/format"
	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
)

// A malformed stored config must be an error, not a silently empty Config.
// Returning a zero value would drop the template and emit a bare document
// without its selectors, routing rules and dns block, and the subscription itself
// would still look healthy to the operator.
func TestParseConfigRejectsMalformedJSON(t *testing.T) {
	if _, err := parseConfig(format.FormatConfig(`{"template":`)); err == nil {
		t.Fatal("malformed config must return an error")
	}
}

func TestParseConfigAcceptsEmptyBlob(t *testing.T) {
	c, err := parseConfig(nil)
	if err != nil {
		t.Fatalf("nil config must be accepted: %v", err)
	}
	if c.Template != "" {
		t.Fatalf("nil config must have no template, got %q", c.Template)
	}
}

// The generator must propagate the error rather than emit a bare document.
func TestGenerateRejectsMalformedConfig(t *testing.T) {
	var g Generator
	if _, err := g.Generate(format.FormatConfig(`{"template":`)); err == nil {
		t.Fatal("Generate must fail on a malformed config")
	}
}

func TestParseConfigDecodesTemplate(t *testing.T) {
	c, err := parseConfig(format.FormatConfig(`{"template":"fixture"}`))
	if err != nil {
		t.Fatalf("valid config must be accepted: %v", err)
	}
	if c.Template != "fixture" {
		t.Fatalf("template not decoded: %q", c.Template)
	}
}

func TestGenerateRejectsInvalidTemplatesAndTags(t *testing.T) {
	proxy, err := node.New(map[string]any{
		"name":   "node",
		"type":   "vless",
		"server": "node.example",
		"port":   443,
		"uuid":   "00000000-0000-0000-0000-000000000001",
	})
	if err != nil {
		t.Fatal(err)
	}

	push := func(g *Generator) { g.Push(proxy, "node") }
	duplicate := func(g *Generator) {
		g.Push(proxy, "node")
		g.Push(proxy, "node")
	}

	tests := []struct {
		name     string
		template string
		want     string
		setup    func(*Generator)
	}{
		{"null", "null", "template is empty/null", nil},
		{"outbounds not a list", `{"outbounds":"broken"}`, "template outbounds must be a list", nil},
		{"outbound not a map", `{"outbounds":[7]}`, "template outbound 0 must be a map", nil},
		{"selector members not a list", `{"outbounds":[{"type":"selector","tag":"Select","outbounds":"broken"}]}`, `template outbound 0 ("Select") outbounds must be a list`, nil},
		{"urltest members not a list", `{"outbounds":[{"type":"urltest","tag":"Test","outbounds":"broken"}]}`, `template outbound 0 ("Test") outbounds must be a list`, nil},
		{"selector member not a string", `{"outbounds":[{"type":"selector","tag":"Select","outbounds":[7]}]}`, `template outbound 0 ("Select") outbounds[0] must be a string`, nil},
		{"urltest member not a string", `{"outbounds":[{"type":"urltest","tag":"Test","outbounds":[false]}]}`, `template outbound 0 ("Test") outbounds[0] must be a string`, nil},
		{"selector default not a string", `{"outbounds":[{"type":"selector","tag":"Select","default":7,"outbounds":[]}]}`, `template outbound 0 ("Select") default must be a string`, nil},
		{"selector tag collision", `{"outbounds":[{"type":"selector","tag":"node","outbounds":[]}]}`, `duplicate outbound tag "node"`, push},
		{"infrastructure tag collision", `{"outbounds":[{"type":"direct","tag":"node"}]}`, `duplicate outbound tag "node"`, push},
		{"duplicate template tags", `{"outbounds":[{"type":"direct","tag":"same"},{"type":"direct","tag":"same"}]}`, `duplicate outbound tag "same"`, nil},
		{"duplicate pushed tags", "", `duplicate outbound tag "node"`, duplicate},
		{"duplicate pushed tags with template", `{"outbounds":[]}`, `duplicate outbound tag "node"`, duplicate},
		{"route not a map", `{"route":"broken"}`, "template route must be a map", nil},
		{"route rules not a list", `{"route":{"rules":"broken"}}`, "template route.rules must be a list", nil},
		{"route final not a string", `{"route":{"final":7}}`, "template route.final must be a string", nil},
		{"route rule not a map", `{"route":{"rules":[7]}}`, "template route.rules[0] must be a map", nil},
		{"route rule outbound not a string", `{"route":{"rules":[{"outbound":7}]}}`, "template route.rules[0].outbound must be a string", nil},
		{"nested route rules not a list", `{"route":{"rules":[{"rules":"broken"}]}}`, "template route.rules[0].rules must be a list", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config, err := json.Marshal(map[string]string{"template": tt.template})
			if err != nil {
				t.Fatal(err)
			}
			var g Generator
			if tt.setup != nil {
				tt.setup(&g)
			}
			if _, err := g.Generate(format.FormatConfig(config)); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Generate error = %v, want %q", err, tt.want)
			}
		})
	}
}

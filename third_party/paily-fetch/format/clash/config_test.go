package clash

import (
	"encoding/json"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/internal/format"
	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
	"gopkg.in/yaml.v3"
)

// A malformed stored config must be an error, not a silently empty Config.
// Returning a zero value would drop the template and emit a bare document
// without its proxy-groups and rules, and the subscription itself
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

func TestRegionMainSelectionKeepsLogicalNodesOnly(t *testing.T) {
	template := "mixed-port: 7890\nproxies: []\nproxy-groups:\n  - name: Connect\n    type: select\n    proxies: [自动选择, 故障转移]\n  - name: 自动选择\n    type: url-test\n    proxies: []\n  - name: 故障转移\n    type: fallback\n    proxies: []\n"
	config, err := json.Marshal(map[string]string{"template": template})
	if err != nil {
		t.Fatal(err)
	}

	ordinary, err := node.New(map[string]any{
		"name":   "ordinary",
		"type":   "vless",
		"server": "ordinary.example",
		"port":   443,
		"uuid":   "00000000-0000-0000-0000-000000000001",
	})
	if err != nil {
		t.Fatal(err)
	}
	prisma, err := node.New(map[string]any{
		"name":   "Prisma-Tokyo-XHTTP",
		"type":   "vless",
		"server": "r8lvhgnrg1wqauptn4lzw25n.nrt.prisma.build",
		"port":   443,
		"uuid":   "11111111-1111-1111-1111-111111111111",
	})
	if err != nil {
		t.Fatal(err)
	}

	g := (&Factory{}).NewGenerator().(*Generator)
	g.EnableRegionMainSelection()
	g.PushWithRegion(ordinary, "ordinary", "US")
	g.PushFallback(prisma, "Prisma-Tokyo-XHTTP", []string{"167.179.74.253", "167.179.70.109", "r8lvhgnrg1wqauptn4lzw25n.nrt.prisma.build"})
	g.AddRegionMember("Prisma-Tokyo-XHTTP", "JP")

	out, err := g.Generate(format.FormatConfig(config))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Proxies     []map[string]any `yaml:"proxies"`
		ProxyGroups []map[string]any `yaml:"proxy-groups"`
	}
	if err := yaml.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Proxies) != 4 {
		t.Fatalf("proxy leaves = %d, want ordinary + three Prisma leaves", len(doc.Proxies))
	}
	groups := make(map[string]map[string]any, len(doc.ProxyGroups))
	for _, group := range doc.ProxyGroups {
		name, _ := group["name"].(string)
		groups[name] = group
	}
	connect, ok := groups["Connect"]
	if !ok {
		t.Fatal("missing Connect group")
	}
	if got := connect["proxies"].([]any); len(got) != 4 || got[0] != "自动选择" || got[1] != "故障转移" || got[2] != "🇯🇵 JP 节点" || got[3] != "🇺🇸 US 节点" {
		t.Fatalf("Connect members = %#v", connect["proxies"])
	}
	all, ok := groups["全部节点"]
	if !ok {
		t.Fatal("missing all-nodes group")
	}
	if got := all["proxies"].([]any); len(got) != 2 || got[0] != "ordinary" || got[1] != "Prisma-Tokyo-XHTTP" {
		t.Fatalf("all-nodes members = %#v", all["proxies"])
	}
	jp, ok := groups["🇯🇵 JP 节点"]
	if !ok || jp["interval"] != 21600 || jp["lazy"] != true {
		t.Fatalf("JP group = %#v", jp)
	}
	fallback, ok := groups["Prisma-Tokyo-XHTTP"]
	if !ok || fallback["interval"] != 3600 || fallback["lazy"] != true {
		t.Fatalf("Prisma fallback group = %#v", fallback)
	}
	if got := fallback["proxies"].([]any); len(got) != 3 {
		t.Fatalf("Prisma fallback members = %#v", fallback["proxies"])
	}
}

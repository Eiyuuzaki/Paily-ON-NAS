package clash

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/internal/format"
	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
	"gopkg.in/yaml.v3"
)

func TestGenerateSmartAndFallbackReachable(t *testing.T) {
	g := &Generator{}
	g.EnableRegionMainSelection()
	g.PushWithRegion(clashTestProxy(t), "node-1", "US")
	g.PushSmart("US", "node-1")
	g.PushWithRegion(clashTestProxy(t), "node-2", "US")
	g.PushSmart("US", "node-2")
	g.PushFallback(clashTestProxy(t), "fallback", []string{"192.0.2.1", "192.0.2.2"})

	template := `proxy-groups:
  - name: 自动选择
    type: select
    proxies:
      - DIRECT
  - name: 其它
    type: url-test
    proxies:
      - DIRECT
`
	raw, err := json.Marshal(map[string]string{"template": template})
	if err != nil {
		t.Fatal(err)
	}
	data, err := g.Generate(format.FormatConfig(raw))
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	var out struct {
		Proxies     []map[string]any `yaml:"proxies"`
		ProxyGroups []map[string]any `yaml:"proxy-groups"`
	}
	if err := yaml.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	first := out.ProxyGroups[0]
	proxies, _ := first["proxies"].([]any)
	wantRegion := regionFlag("US") + " US 节点"
	wantSmart := regionFlag("US") + " US·智能"
	foundRegion, foundSmart := false, false
	for _, p := range proxies {
		if s, _ := p.(string); s == wantRegion {
			foundRegion = true
		} else if s == wantSmart {
			foundSmart = true
		}
	}
	if !foundRegion || !foundSmart {
		t.Fatalf("first select members %v missing region=%v smart=%v", proxies, foundRegion, foundSmart)
	}
	var fallback map[string]any
	for _, grp := range out.ProxyGroups {
		if grp["name"] == "fallback" {
			fallback = grp
			break
		}
	}
	if fallback == nil {
		t.Fatal("fallback group not generated")
	}
	if fallback["url"] != "https://cp.cloudflare.com/generate_204" {
		t.Fatalf("fallback url = %v", fallback["url"])
	}
}

func TestGenerateRegionMainSelectNotFirst(t *testing.T) {
	g := &Generator{}
	g.EnableRegionMainSelection()
	g.PushWithRegion(clashTestProxy(t), "node-1", "US")

	template := `proxy-groups:
  - name: 其它
    type: url-test
    proxies:
      - DIRECT
  - name: 自动选择
    type: select
    proxies:
      - DIRECT
`
	raw, err := json.Marshal(map[string]string{"template": template})
	if err != nil {
		t.Fatal(err)
	}
	data, err := g.Generate(format.FormatConfig(raw))
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	var out struct {
		ProxyGroups []map[string]any `yaml:"proxy-groups"`
	}
	if err := yaml.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	want := regionFlag("US") + " US 节点"
	has := func(idx int) bool {
		proxies, _ := out.ProxyGroups[idx]["proxies"].([]any)
		for _, p := range proxies {
			if s, _ := p.(string); s == want {
				return true
			}
		}
		return false
	}
	if !has(1) {
		t.Fatalf("first select at index 1 missing region group %q", want)
	}
	if has(0) {
		t.Fatalf("non-select group at index 0 unexpectedly has region group %q", want)
	}
}

func TestGenerateRegionMainNoSelectErrors(t *testing.T) {
	g := &Generator{}
	g.EnableRegionMainSelection()
	g.Push(clashTestProxy(t), "node-1")

	template := `proxy-groups:
  - name: 其它
    type: url-test
    proxies:
      - DIRECT
`
	raw, err := json.Marshal(map[string]string{"template": template})
	if err != nil {
		t.Fatal(err)
	}
	_, err = g.Generate(format.FormatConfig(raw))
	if err == nil || !strings.Contains(err.Error(), "region-main") || !strings.Contains(err.Error(), "select") {
		t.Fatalf("expected region-main no-select error, got %v", err)
	}
}

func TestGenerateDanglingExistingMemberErrors(t *testing.T) {
	g := &Generator{}
	g.Push(clashTestProxy(t), "node-1")

	template := `proxy-groups:
  - name: 自动选择
    type: select
    proxies:
      - DIRECT
      - does-not-exist
`
	raw, err := json.Marshal(map[string]string{"template": template})
	if err != nil {
		t.Fatal(err)
	}
	_, err = g.Generate(format.FormatConfig(raw))
	if err == nil {
		t.Fatal("expected dangling member error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "自动选择") || !strings.Contains(msg, "proxies[1]") || !strings.Contains(msg, "does-not-exist") {
		t.Fatalf("error missing group/index/member: %v", err)
	}
}

func TestGenerateExistingMembersAccepted(t *testing.T) {
	g := &Generator{}
	g.Push(clashTestProxy(t), "node-1")

	template := `proxy-groups:
  - name: 自动选择
    type: select
    proxies:
      - DIRECT
      - 备用组
      - node-1
  - name: 备用组
    type: url-test
    proxies:
      - DIRECT
`
	raw, err := json.Marshal(map[string]string{"template": template})
	if err != nil {
		t.Fatal(err)
	}
	data, err := g.Generate(format.FormatConfig(raw))
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	var out struct {
		ProxyGroups []map[string]any `yaml:"proxy-groups"`
	}
	if err := yaml.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	proxies, _ := out.ProxyGroups[0]["proxies"].([]any)
	count := 0
	for _, p := range proxies {
		if s, _ := p.(string); s == "node-1" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("node-1 appears %d times in %v", count, proxies)
	}
}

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
	if got := connect["proxies"].([]any); len(got) != 5 || got[0] != "自动选择" || got[1] != "故障转移" || got[2] != "🇯🇵 JP 节点" || got[3] != "🇺🇸 US 节点" || got[4] != "全部节点" {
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

func clashTestProxy(t *testing.T) *node.ProxyNode {
	t.Helper()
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
	return proxy
}

func assertUniqueClashProxyNames(t *testing.T, g *Generator) {
	t.Helper()
	seen := make(map[string]struct{}, len(g.items))
	for i, item := range g.items {
		name, ok := item["name"].(string)
		if !ok {
			t.Fatalf("proxy %d has a non-string name: %#v", i, item["name"])
		}
		if _, exists := seen[name]; exists {
			t.Fatalf("proxy name %q appears more than once", name)
		}
		seen[name] = struct{}{}
	}
}

func TestGenerateEmitsFallbackWithoutRegionMain(t *testing.T) {
	proxy := clashTestProxy(t)
	var g Generator
	members := g.PushFallback(proxy, "fallback", []string{"192.0.2.1", "192.0.2.2"})
	config := format.FormatConfig(`{"template":"proxy-groups:\n  - name: Connect\n    type: select\n    proxies: []\n"}`)
	out, err := g.Generate(config)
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
	if len(doc.ProxyGroups) != 2 || doc.ProxyGroups[0]["name"] != "Connect" || doc.ProxyGroups[1]["name"] != "fallback" {
		t.Fatalf("proxy-groups = %#v", doc.ProxyGroups)
	}
	groups := make(map[string]map[string]any, len(doc.ProxyGroups))
	for _, group := range doc.ProxyGroups {
		name, _ := group["name"].(string)
		groups[name] = group
	}
	if _, exists := groups["全部节点"]; exists {
		t.Fatal("region-main disabled but all-nodes group emitted")
	}
	fallback := groups["fallback"]
	if fallback["type"] != "fallback" || fallback["interval"] != 3600 || fallback["lazy"] != true {
		t.Fatalf("fallback group = %#v", fallback)
	}
	got := fallback["proxies"].([]any)
	if len(got) != len(members) {
		t.Fatalf("fallback members = %#v, want %#v", got, members)
	}
	for i, member := range members {
		if got[i] != member {
			t.Fatalf("fallback members = %#v, want %#v", got, members)
		}
	}
	connect := groups["Connect"]["proxies"].([]any)
	if len(connect) != 1 || connect[0] != "fallback" {
		t.Fatalf("Connect members = %#v", connect)
	}
	// Ordinary groups expose the logical name, which must resolve to a group.
	for _, member := range connect {
		name, _ := member.(string)
		if _, ok := groups[name]; !ok {
			t.Fatalf("unresolved ordinary group member %q", name)
		}
	}
}

func TestPushFallbackReservesLogicalNames(t *testing.T) {
	proxy := clashTestProxy(t)
	var g Generator
	g.PushFallback(proxy, "node · 主力", []string{"192.0.2.1"})
	members := g.PushFallback(proxy, "node", []string{"192.0.2.2"})
	if len(members) != 1 || members[0] != "node · 主力 (2)" {
		t.Fatalf("fallback member collided with an earlier group: %#v", members)
	}
	assertUniqueClashProxyNames(t, &g)
}

func TestPushFallbackUniquifiesLeafNames(t *testing.T) {
	proxy := clashTestProxy(t)
	var g Generator

	g.Push(proxy, "node · 主力")
	members := g.PushFallback(proxy, "node", []string{"192.0.2.1", "192.0.2.2"})
	if len(members) != 2 || members[0] != "node · 主力 (2)" || members[1] != "node · 备用" {
		t.Fatalf("fallback members = %#v", members)
	}
	assertUniqueClashProxyNames(t, &g)
}

func TestPushFallbackUniquifiesMoreThanThreeLeaves(t *testing.T) {
	proxy := clashTestProxy(t)
	var g Generator

	members := g.PushFallback(proxy, "node", []string{
		"192.0.2.1",
		"192.0.2.2",
		"192.0.2.3",
		"192.0.2.4",
		"192.0.2.5",
	})
	if len(members) != 5 {
		t.Fatalf("fallback members = %#v", members)
	}
	assertUniqueClashProxyNames(t, &g)
}

func TestPushFallbackWithNoServersReturnsPushedName(t *testing.T) {
	proxy := clashTestProxy(t)
	var g Generator

	members := g.PushFallback(proxy, "node", nil)
	if len(members) != 1 || members[0] != "node" {
		t.Fatalf("fallback members = %#v", members)
	}
	if len(g.items) != 1 || g.items[0]["name"] != "node" {
		t.Fatalf("pushed items = %#v", g.items)
	}
}

func TestGenerateRejectsInvalidTemplatesAndNames(t *testing.T) {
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
	regionMain := func(g *Generator) { g.EnableRegionMainSelection() }
	region := func(g *Generator) { g.PushWithRegion(proxy, "node", "JP") }
	fallback := func(g *Generator) {
		g.PushFallback(proxy, "fallback", []string{"192.0.2.1"})
	}
	smart := func(g *Generator) {
		g.Push(proxy, "node")
		g.Push(proxy, "other")
		g.PushSmart("JP", "node")
		g.PushSmart("JP", "other")
	}
	fallbackLeaf := func(g *Generator) {
		g.Push(proxy, "fallback")
		g.PushFallback(proxy, "fallback", []string{"192.0.2.1"})
	}

	duplicate := func(g *Generator) {
		g.Push(proxy, "node")
		g.Push(proxy, "node")
	}
	generatedLeaf := func(g *Generator) {
		g.EnableRegionMainSelection()
		g.Push(proxy, "全部节点")
	}
	generatedDuplicate := func(g *Generator) {
		g.EnableRegionMainSelection()
		g.PushFallback(proxy, "全部节点", []string{"192.0.2.1"})
	}

	tests := []struct {
		name     string
		template string
		want     string
		setup    func(*Generator)
	}{
		{"null", "null", "template is empty/null", nil},
		{"tilde", "~", "template is empty/null", nil},
		{"whitespace", " \n\n", "template is empty/null", nil},
		{"group members", `{"proxy-groups":[{"name":"Connect","type":"select","proxies":"broken"}]}`, `proxy-group 0 ("Connect") proxies must be a list`, nil},
		{"group proxy member not a string", `{"proxy-groups":[{"name":"Connect","type":"select","proxies":[7]}]}`, `proxy-group 0 ("Connect") proxies[0] must be a string`, nil},
		{"region-main group members", `{"proxy-groups":[{"name":"Connect","type":"select","proxies":"broken"}]}`, `proxy-group 0 ("Connect") proxies must be a list`, regionMain},
		{"groups not a list", `{"proxy-groups":"broken"}`, "template proxy-groups must be a list", nil},
		{"group not a map", `{"proxy-groups":["broken"]}`, "template proxy-group 0 must be a map", nil},
		{"missing group name", `{"proxy-groups":[{}]}`, "must have a non-empty string name", nil},
		{"empty group name", `{"proxy-groups":[{"name":""}]}`, "must have a non-empty string name", nil},
		{"non-string group name", `{"proxy-groups":[{"name":7}]}`, "must have a non-empty string name", nil},
		{"missing group type", `{"proxy-groups":[{"name":"Connect"}]}`, `proxy-group 0 ("Connect") type must be a non-empty string`, nil},
		{"non-string group type", `{"proxy-groups":[{"name":"Connect","type":7}]}`, `proxy-group 0 ("Connect") type must be a non-empty string`, nil},
		{"region collision", `{"proxy-groups":[{"name":"🇯🇵 JP 节点","type":"select"}]}`, `generated proxy-group name "🇯🇵 JP 节点"`, region},
		{"all-nodes collision", `{"proxy-groups":[{"name":"全部节点","type":"select"}]}`, `generated proxy-group name "全部节点"`, regionMain},
		{"fallback collision", `{"proxy-groups":[{"name":"fallback","type":"select"}]}`, `generated proxy-group name "fallback"`, fallback},
		{"smart collision", `{"proxy-groups":[{"name":"🇯🇵 JP·智能","type":"select"}]}`, `generated proxy-group name "🇯🇵 JP·智能"`, smart},
		{"group and leaf collision", `{"proxy-groups":[{"name":"node","type":"select"}]}`, `template proxy-group 0 ("node") collides with proxy name`, push},
		{"duplicate template groups", `{"proxy-groups":[{"name":"Connect","type":"select"},{"name":"Connect","type":"select"}]}`, `duplicate template proxy-group name "Connect"`, nil},
		{"duplicate pushed names", "", `duplicate proxy name "node"`, duplicate},
		{"duplicate pushed names with template", `{"proxy-groups":[{"name":"Connect","type":"select"}]}`, `duplicate proxy name "node"`, duplicate},
		{"generated group and leaf collision", `{"proxy-groups":[{"name":"Connect","type":"select"}]}`, `generated proxy-group name "全部节点" collides with proxy name`, generatedLeaf},
		{"fallback group and leaf collision without region-main", `{"proxy-groups":[{"name":"Connect","type":"select"}]}`, `generated proxy-group name "fallback" collides with proxy name`, fallbackLeaf},
		{"duplicate generated groups", `{"proxy-groups":[{"name":"Connect","type":"select"}]}`, `generated proxy-group name "全部节点" collides with another proxy-group`, generatedDuplicate},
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

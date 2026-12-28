package clash

import (
	"encoding/base64"
	"fmt"
	"maps"
	"sort"
	"strconv"
	"strings"

	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/internal/format"
	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
	"gopkg.in/yaml.v3"
)

// Generator implements format.FormatGenerator for the clash output format.
// It collects proxy entries as clash map[string]any items and serialises them
// as a YAML document with a top-level "proxies:" list.
//
// All clash-supported proxy types are accepted; no skip conditions apply.
type Generator struct {
	items             []map[string]any
	exposedNames      []string
	emittedNames      map[string]struct{}
	regionNames       map[string][]string
	fallbackGroups    []fallbackGroup
	regionMainEnabled bool
	// smartGroups maps a region to the member names that belong to its
	// "·智能" load-balance group (one member per CF account). Kept separate
	// from regionNames so those nodes still appear in the normal region group.
	smartGroups map[string][]string
}

type fallbackGroup struct {
	name    string
	members []string
}

var _ format.FormatGenerator = (*Generator)(nil)

// EntryCount counts output proxy leaves, not groups or input candidates.
func (g *Generator) EntryCount() int { return len(g.items) }

// Push appends a proxy entry to the internal list.
// If name is non-empty it overrides the "name" field in the output entry;
// otherwise the original n.Name() value is kept.
// FormatConfig is not used by the clash format and may be nil.
func (g *Generator) Push(n *node.ProxyNode, name string) {
	entry := maps.Clone(n.ClashMap())
	resolvedName := name
	if resolvedName == "" {
		resolvedName = n.Name()
	}
	entry["name"] = resolvedName
	if entry["ech-opts"] == nil {
		if ech, ok := node.ExplicitECH(entry); ok && len(ech.Config) > 0 {
			entry["ech-opts"] = map[string]any{"enable": true, "config": base64.StdEncoding.EncodeToString(ech.Config)}
		}
	}
	g.recordEmittedName(resolvedName)
	g.items = append(g.items, entry)
	g.exposedNames = append(g.exposedNames, resolvedName)
}

// EnableRegionMainSelection makes the first select group point at generated
// region groups and adds a separate all-nodes group.
func (g *Generator) EnableRegionMainSelection() {
	g.regionMainEnabled = true
}

// AddRegionMember registers a logical proxy name in its generated region group.
func (g *Generator) AddRegionMember(name, region string) {
	if region == "" || region == "CN" || name == "" {
		return
	}
	if g.regionNames == nil {
		g.regionNames = make(map[string][]string)
	}
	g.regionNames[region] = append(g.regionNames[region], name)
}

// PushFallback emits internal proxy leaves, exposes one logical fallback group
// name, and returns the final names assigned to its leaves.
func (g *Generator) PushFallback(n *node.ProxyNode, name string, servers []string) []string {
	if name == "" {
		name = n.Name()
	}
	if len(servers) == 0 {
		g.Push(n, name)
		if name == "" {
			name = n.Name()
		}
		return []string{name}
	}
	// Reserve the group in the leaf namespace before uniquifying members.
	// Existing leaf collisions remain errors for Generate, not silent renames.
	g.recordEmittedName(name)
	items := make([]map[string]any, 0, len(servers))
	members := make([]string, 0, len(servers))
	for i, server := range servers {
		entry := maps.Clone(n.ClashMap())
		entry["server"] = server
		memberName := uniqueName(fallbackMemberName(name, i), g.emittedNames)
		entry["name"] = memberName
		if entry["ech-opts"] == nil {
			if ech, ok := node.ExplicitECH(entry); ok && len(ech.Config) > 0 {
				entry["ech-opts"] = map[string]any{"enable": true, "config": base64.StdEncoding.EncodeToString(ech.Config)}
			}
		}
		items = append(items, entry)
		members = append(members, memberName)
	}
	g.items = append(g.items, items...)
	g.exposedNames = append(g.exposedNames, name)
	g.fallbackGroups = append(g.fallbackGroups, fallbackGroup{name: name, members: members})
	return members
}

func fallbackMemberName(name string, index int) string {
	labels := []string{"主力", "备用", "域名兜底"}
	label := "入口"
	if index >= 0 && index < len(labels) {
		label = labels[index]
	}
	return name + " · " + label
}

// stripDanglingDialerProxies removes per-entry "dialer-proxy" references
// that cannot resolve inside this document: a non-string value, a
// self-reference, or a name no emitted leaf/group carries. One such entry
// (typically a source-supplied relay name that distribution renaming
// orphaned) makes mihomo reject the entire subscription; dropping just
// the field degrades that node to direct dialling, matching sing-box and
// links, which cannot express the reference at all. Built-in targets
// (DIRECT and friends) always resolve and are kept.
func (g *Generator) stripDanglingDialerProxies(targets map[string]bool) {
	builtins := map[string]bool{
		"DIRECT": true, "REJECT": true, "REJECT-DROP": true,
		"PASS": true, "COMPATIBLE": true,
	}
	for _, entry := range g.items {
		for k, v := range entry {
			if !strings.EqualFold(k, "dialer-proxy") && !strings.EqualFold(k, "dialer_proxy") {
				continue
			}
			target, ok := v.(string)
			self, _ := entry["name"].(string)
			// Only the canonical spelling is a mihomo field; variants are
			// dead weight other formats ignore, so drop them outright.
			if k != "dialer-proxy" || !ok || target == "" || target == self || (!targets[target] && !builtins[target]) {
				delete(entry, k)
			}
		}
	}
	g.stripDialerProxyCycles()
}

// stripDialerProxyCycles breaks reference cycles among leaves
// (A dials through B, B dials through A): every reference resolves, so
// the dangling check keeps them, but mihomo cannot dial a cycle and
// rejects/loops the config. Each leaf has at most one dialer-proxy
// edge, so walking the functional graph from each leaf (in name order,
// for determinism) and stripping the edge that closes a cycle leaves
// the rest of the chain intact, degrading one node to direct dialling.
// Edges to groups/builtins are terminal here: they are not leaves.
func (g *Generator) stripDialerProxyCycles() {
	byName := make(map[string]map[string]any, len(g.items))
	names := make([]string, 0, len(g.items))
	for _, entry := range g.items {
		if name, ok := entry["name"].(string); ok && name != "" {
			if _, dup := byName[name]; !dup {
				names = append(names, name)
			}
			byName[name] = entry
		}
	}
	sort.Strings(names)
	const done = 2
	state := make(map[string]int, len(names))
	for _, start := range names {
		if state[start] == done {
			continue
		}
		var path []string
		inPath := make(map[string]bool)
		for cur := start; ; {
			if state[cur] == done {
				break
			}
			if inPath[cur] {
				// The last node on the path holds the edge that
				// closes the cycle; strip only that one.
				delete(byName[path[len(path)-1]], "dialer-proxy")
				break
			}
			entry, ok := byName[cur]
			if !ok {
				break
			}
			inPath[cur] = true
			path = append(path, cur)
			target, _ := entry["dialer-proxy"].(string)
			if target == "" {
				break
			}
			if _, isLeaf := byName[target]; !isLeaf {
				break
			}
			cur = target
		}
		for _, name := range path {
			state[name] = done
		}
	}
}

func (g *Generator) recordEmittedName(name string) {
	if g.emittedNames == nil {
		g.emittedNames = make(map[string]struct{})
	}
	g.emittedNames[name] = struct{}{}
}

func uniqueName(name string, taken map[string]struct{}) string {
	if _, exists := taken[name]; !exists {
		taken[name] = struct{}{}
		return name
	}
	for n := 2; ; n++ {
		candidate := name + " (" + strconv.Itoa(n) + ")"
		if _, exists := taken[candidate]; !exists {
			taken[candidate] = struct{}{}
			return candidate
		}
	}
}

func (g *Generator) PushWithRegion(n *node.ProxyNode, name, region string) {
	g.Push(n, name)
	if region == "" || region == "CN" {
		return
	}
	if name == "" {
		name = n.Name()
	}
	if g.regionNames == nil {
		g.regionNames = make(map[string][]string)
	}
	g.regionNames[region] = append(g.regionNames[region], name)
}

// PushSmart registers a pushed node name as a member of its region's "·智能"
// load-balance group. One member per CF account, so the group splits
// connections ~1:1 across accounts and their daily Workers quotas.
func (g *Generator) PushSmart(region, name string) {
	if region == "" || name == "" {
		return
	}
	if g.smartGroups == nil {
		g.smartGroups = make(map[string][]string)
	}
	g.smartGroups[region] = append(g.smartGroups[region], name)
}

// regionFlag converts a two-letter ISO country code to its flag emoji.
//
// The length check must happen on runes, not bytes: a two-byte single-rune
// string (e.g. "é") passes a byte-length check but would index past the end
// of the rune slice and panic. Non A-Z input also has no flag representation.
func regionFlag(code string) string {
	rs := []rune(strings.ToUpper(code))
	if len(rs) != 2 {
		return ""
	}
	for _, r := range rs {
		if r < 'A' || r > 'Z' {
			return ""
		}
	}
	return string(rune(0x1F1E6+(rs[0]-'A'))) + string(rune(0x1F1E6+(rs[1]-'A')))
}

// Generate serialises all pushed entries as YAML.
//
// When config contains a non-empty Template string, the template is parsed as
// a full Clash YAML config and the generator:
//   - replaces the top-level "proxies" list with all pushed nodes, and
//   - appends every pushed node's name to the "proxies" list of every proxy-group.
//
// When config is nil or Template is empty, a plain document is emitted:
//
//	proxies:
//	  - {name: ..., type: ..., ...}
func (g *Generator) Generate(cfg format.FormatConfig) ([]byte, error) {
	c, err := parseConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("clash generator: parse config: %w", err)
	}
	leafNames := make(map[string]bool, len(g.items))
	for _, entry := range g.items {
		name, _ := entry["name"].(string)
		if leafNames[name] {
			return nil, fmt.Errorf("clash generator: duplicate proxy name %q", name)
		}
		leafNames[name] = true
	}
	if c.Template == "" {
		g.stripDanglingDialerProxies(leafNames)
		out := map[string][]map[string]any{"proxies": g.items}
		data, err := yaml.Marshal(out)
		if err != nil {
			return nil, fmt.Errorf("clash generator: yaml.Marshal: %w", err)
		}
		return data, nil
	}

	// Template mode: parse the full Clash config and inject nodes.
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(c.Template), &doc); err != nil {
		return nil, fmt.Errorf("clash generator: parse template YAML: %w", err)
	}
	if doc == nil {
		return nil, fmt.Errorf("clash generator: template is empty/null")
	}

	// Replace the proxies list.
	doc["proxies"] = g.items

	// Append exposed node names to ordinary groups. Region mode replaces the
	// first select group's members with region groups and adds an all-nodes tab.
	names := g.proxyNames()
	groups, groupsOK := doc["proxy-groups"].([]any)
	if doc["proxy-groups"] != nil && !groupsOK {
		return nil, fmt.Errorf("clash generator: template proxy-groups must be a list")
	}
	regionGroupNames := g.regionGroupNames()
	smartCodes := make([]string, 0, len(g.smartGroups))
	for code, members := range g.smartGroups {
		if len(members) >= 2 {
			smartCodes = append(smartCodes, code)
		}
	}
	sort.Strings(smartCodes)
	smartNames := make([]string, 0, len(smartCodes))
	for _, code := range smartCodes {
		smartNames = append(smartNames, regionFlag(code)+" "+code+"·智能")
	}
	if groupsOK {
		// Group and proxy names share a namespace, so validate all names before
		// adding generated groups.
		groupNames := make(map[string]bool, len(groups))
		firstSelect := -1
		for i, grp := range groups {
			gm, ok := grp.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("clash generator: template proxy-group %d must be a map", i)
			}
			name, ok := gm["name"].(string)
			if !ok || name == "" {
				return nil, fmt.Errorf("clash generator: template proxy-group %d must have a non-empty string name", i)
			}
			if groupNames[name] {
				return nil, fmt.Errorf("clash generator: duplicate template proxy-group name %q at index %d", name, i)
			}
			if leafNames[name] {
				return nil, fmt.Errorf("clash generator: template proxy-group %d (%q) collides with proxy name", i, name)
			}
			groupType, ok := gm["type"].(string)
			if !ok || groupType == "" {
				return nil, fmt.Errorf("clash generator: template proxy-group %d (%q) type must be a non-empty string", i, name)
			}
			if firstSelect < 0 && groupType == "select" {
				firstSelect = i
			}
			groupNames[name] = true
		}

		// Use the same gate for fallback emission and collision validation;
		// exposed fallback names must exist even outside region-main mode.
		emitFallbackGroups := len(g.fallbackGroups) > 0
		var generatedNames []string
		if g.regionMainEnabled {
			generatedNames = append(generatedNames, "全部节点")
		}
		if emitFallbackGroups {
			for _, fallback := range g.fallbackGroups {
				generatedNames = append(generatedNames, fallback.name)
			}
		}
		generatedNames = append(generatedNames, regionGroupNames...)
		generatedNames = append(generatedNames, smartNames...)
		for _, name := range generatedNames {
			if groupNames[name] {
				return nil, fmt.Errorf("clash generator: generated proxy-group name %q collides with another proxy-group", name)
			}
			if leafNames[name] {
				return nil, fmt.Errorf("clash generator: generated proxy-group name %q collides with proxy name", name)
			}
			groupNames[name] = true
		}

		// Dialer references may target leaves or any group that will be
		// emitted (template, region, smart, fallback, all-nodes).
		dialerTargets := make(map[string]bool, len(leafNames)+len(groupNames))
		for name := range leafNames {
			dialerTargets[name] = true
		}
		for name := range groupNames {
			dialerTargets[name] = true
		}
		g.stripDanglingDialerProxies(dialerTargets)

		if g.regionMainEnabled && firstSelect < 0 {
			return nil, fmt.Errorf("clash generator: region-main requires a select proxy-group in template")
		}
		if len(smartNames) > 0 && firstSelect < 0 {
			return nil, fmt.Errorf("clash generator: generated smart proxy-groups require a select proxy-group in template")
		}
		exposedSet := make(map[string]bool, len(g.exposedNames))
		for _, name := range g.exposedNames {
			exposedSet[name] = true
		}
		builtinMembers := map[string]bool{
			"DIRECT":      true,
			"REJECT":      true,
			"REJECT-DROP": true,
			"PASS":        true,
			"COMPATIBLE":  true,
		}

		for i, grp := range groups {
			gm := grp.(map[string]any)
			existing, ok := gm["proxies"].([]any)
			if gm["proxies"] != nil && !ok {
				return nil, fmt.Errorf("clash generator: template proxy-group %d (%q) proxies must be a list", i, gm["name"])
			}
			for j, member := range existing {
				memberName, ok := member.(string)
				if !ok {
					return nil, fmt.Errorf("clash generator: template proxy-group %d (%q) proxies[%d] must be a string", i, gm["name"], j)
				}
				if !leafNames[memberName] && !exposedSet[memberName] && !groupNames[memberName] && !builtinMembers[memberName] {
					return nil, fmt.Errorf("clash generator: template proxy-group %d (%q) proxies[%d] references unknown member %q", i, gm["name"], j, memberName)
				}
			}
			if g.regionMainEnabled && i == firstSelect {
				gm["proxies"] = appendUniqueMembers(existing, regionGroupNames, smartNames, []string{"全部节点"})
				continue
			}
			if i == firstSelect {
				gm["proxies"] = appendUniqueMembers(existing, names, smartNames)
				continue
			}
			gm["proxies"] = appendUniqueMembers(existing, names)
		}
		if g.regionMainEnabled {
			groups = append(groups, map[string]any{
				"name":    "全部节点",
				"type":    "select",
				"proxies": namesToAny(names),
			})
		}
		if emitFallbackGroups {
			for _, fallback := range g.fallbackGroups {
				groups = append(groups, map[string]any{
					"name":     fallback.name,
					"type":     "fallback",
					"url":      "https://cp.cloudflare.com/generate_204",
					"interval": 3600,
					"lazy":     true,
					"proxies":  namesToAny(fallback.members),
				})
			}
		}
		doc["proxy-groups"] = groups
	}

	// Auto-generate region groups (url-test) from tracked nodes.
	if groups, ok := doc["proxy-groups"].([]any); ok {
		var regionGroups []any
		codes := make([]string, 0, len(g.regionNames))
		for code := range g.regionNames {
			codes = append(codes, code)
		}
		sort.Strings(codes)
		for _, code := range codes {
			names := g.regionNames[code]
			if len(names) == 0 {
				continue
			}
			sorted := append([]string(nil), names...)
			sort.Strings(sorted)
			interval := 300
			if g.regionMainEnabled {
				interval = 21600
			}
			gm := map[string]any{
				"name":      regionFlag(code) + " " + code + " 节点",
				"type":      "url-test",
				"url":       "https://cp.cloudflare.com/generate_204", // 夜间 gstatic 被 GFW 掐，区域组健康检查改 CF 自家（11-18）
				"interval":  interval,
				"tolerance": 50,
				// lazy: an unselected region group must not probe its members.
				// Without it, every client walks all 31 groups every 5 minutes and
				// each walk is one Worker request per node: ~162k requests per
				// device per day against a 100k/day account quota. The template
				// groups already set lazy; this only makes generated ones match.
				"lazy":    true,
				"proxies": sorted,
			}
			regionGroups = append(regionGroups, gm)
		}
		// template groups first (Paily Connect / 自动选择 等核心组), then region groups
		doc["proxy-groups"] = append(groups, regionGroups...)
	}

	// Smart balance groups: one per configured region, holding exactly the
	// per-account members registered via PushSmart. A load-balance group
	// (consistent-hashing) splits connections across the two CF accounts ~1:1,
	// so their daily quotas drain together with no client-side choice. Emitted
	// only when a region has >=2 members, so a single-account region degrades
	// to no group.
	if len(g.smartGroups) > 0 {
		if groups, ok := doc["proxy-groups"].([]any); ok {
			for _, code := range smartCodes {
				members := g.smartGroups[code]
				if len(members) < 2 {
					continue
				}
				ms := append([]string(nil), members...)
				sort.Strings(ms)
				groups = append(groups, map[string]any{
					"name":     regionFlag(code) + " " + code + "·智能",
					"type":     "load-balance",
					"strategy": "consistent-hashing",
					"url":      "https://cp.cloudflare.com/generate_204",
					"interval": 300,
					"lazy":     true,
					"proxies":  ms,
				})
			}
			doc["proxy-groups"] = groups
		}
	}

	// Every group above is appended to the template's list. A template without
	// one used to drop them all without a word, and the output then held proxies
	// that no group referenced, which clients show as an empty selection.
	if len(g.items) > 0 {
		if out, ok := doc["proxy-groups"].([]any); !ok || len(out) == 0 {
			return nil, fmt.Errorf("clash generator: template has no usable proxy-groups, so its %d proxies would be unreachable", len(g.items))
		}
	}

	data, err := yaml.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("clash generator: yaml.Marshal template: %w", err)
	}
	return data, nil
}

func (g *Generator) regionGroupNames() []string {
	codes := make([]string, 0, len(g.regionNames))
	for code := range g.regionNames {
		codes = append(codes, code)
	}
	sort.Strings(codes)
	names := make([]string, 0, len(codes))
	for _, code := range codes {
		if len(g.regionNames[code]) > 0 {
			names = append(names, regionFlag(code)+" "+code+" 节点")
		}
	}
	return names
}

func appendUniqueMembers(existing []any, add ...[]string) []any {
	seen := make(map[string]bool, len(existing))
	for _, member := range existing {
		if name, ok := member.(string); ok {
			seen[name] = true
		}
	}
	for _, names := range add {
		for _, name := range names {
			if seen[name] {
				continue
			}
			seen[name] = true
			existing = append(existing, name)
		}
	}
	return existing
}

func namesToAny(names []string) []any {
	out := make([]any, 0, len(names))
	for _, name := range names {
		out = append(out, name)
	}
	return out
}

// proxyNames returns the logical names exposed to ordinary proxy groups.
func (g *Generator) proxyNames() []string {
	return append([]string(nil), g.exposedNames...)
}

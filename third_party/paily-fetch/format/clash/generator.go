package clash

import (
	"encoding/base64"
	"fmt"
	"maps"
	"sort"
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
	items       []map[string]any
	regionNames map[string][]string
	// smartGroups maps a region to the member names that belong to its
	// "·智能" load-balance group (one member per CF account). Kept separate
	// from regionNames so those nodes still appear in the normal region group.
	smartGroups map[string][]string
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
	if name != "" {
		entry["name"] = name
	}
	if _, native := entry["ech-opts"]; !native {
		if ech, ok := node.ExplicitECH(entry); ok && len(ech.Config) > 0 {
			entry["ech-opts"] = map[string]any{"enable": true, "config": base64.StdEncoding.EncodeToString(ech.Config)}
		}
	}
	g.items = append(g.items, entry)
}

func (g *Generator) PushWithRegion(n *node.ProxyNode, name, region string) {
	g.Push(n, name)
	if region == "" || region == "CN" {
		return
	}
	if g.regionNames == nil {
		g.regionNames = make(map[string][]string)
	}
	if name != "" {
		g.regionNames[region] = append(g.regionNames[region], name)
	}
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
	if c.Template == "" {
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

	// Replace the proxies list.
	doc["proxies"] = g.items

	// Append every pushed node's name to each proxy-group's proxies list.
	names := g.proxyNames()
	if groups, ok := doc["proxy-groups"].([]any); ok {
		for _, grp := range groups {
			gm, ok := grp.(map[string]any)
			if !ok {
				continue
			}
			existing, _ := gm["proxies"].([]any)
			for _, n := range names {
				existing = append(existing, n)
			}
			gm["proxies"] = existing
		}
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
			gm := map[string]any{
				"name":      regionFlag(code) + " " + code + " 节点",
				"type":      "url-test",
				"url":       "https://cp.cloudflare.com/generate_204", // 夜间 gstatic 被 GFW 掐，区域组健康检查改 CF 自家（11-18）
				"interval":  300,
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
			codes := make([]string, 0, len(g.smartGroups))
			for code := range g.smartGroups {
				codes = append(codes, code)
			}
			sort.Strings(codes)
			for _, code := range codes {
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

// proxyNames returns the "name" field of every pushed proxy item, in order.
func (g *Generator) proxyNames() []string {
	names := make([]string, 0, len(g.items))
	for _, item := range g.items {
		if n, ok := item["name"].(string); ok && n != "" {
			names = append(names, n)
		}
	}
	return names
}

package singbox

import (
	"encoding/json"
	"fmt"

	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/internal/format"
	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
)

// Generator implements format.FormatGenerator for the sing-box output format.
// Each Push converts a ClashMap to a sing-box outbound map[string]any and
// appends it to items. Generate serialises all items as JSON {"outbounds": [...]}.
type Generator struct {
	items []map[string]any
}

var _ format.FormatGenerator = (*Generator)(nil)

// EntryCount excludes rejected types and template routing outbounds.
func (g *Generator) EntryCount() int { return len(g.items) }

// skipTypes are protocol types unsupported by sing-box, rejected unconditionally.
var skipTypes = map[string]bool{
	"ssr":         true,
	"wireguard":   true,
	"masque":      true,
	"mieru":       true,
	"sudoku":      true,
	"snell":       true,
	"ssh":         true,
	"trusttunnel": true,
}

// Push converts n's ClashMap to a sing-box outbound and appends it to internal state.
// Unsupported protocols or configurations are skipped with a log message.
// The name parameter overrides the tag in the output; empty string keeps n.Name().
func (g *Generator) Push(n *node.ProxyNode, name string) {
	resolvedName := name
	if resolvedName == "" {
		resolvedName = n.Name()
	}
	ptype := n.Type()
	clash := n.ClashMap()

	// Unconditional type skip
	if skipTypes[ptype] {
		// log.Printf("[SKIP][format/singbox] %q (%s): protocol not supported by sing-box", resolvedName, ptype)
		return
	}

	// Hysteria V1 special modes
	if ptype == "hysteria" {
		if clashStr(clash, "protocol") == "wechat-video" {
			// log.Printf("[SKIP][format/singbox] %q (%s): protocol=wechat-video not supported by sing-box", resolvedName, ptype)
			return
		}
		if clashStr(clash, "protocol") == "faketcp" {
			// log.Printf("[SKIP][format/singbox] %q (%s): protocol=faketcp not supported by sing-box", resolvedName, ptype)
			return
		}
	}

	// Trojan with shadowsocks layer (ss-opts)
	if ptype == "trojan" {
		if v := clash["ss-opts"]; v != nil {
			// log.Printf("[SKIP][format/singbox] %q (%s): ss-opts not supported by sing-box", resolvedName, ptype)
			return
		}
	}

	// TUIC V4 (token-only, no uuid)
	if ptype == "tuic" {
		_, hasToken := clash["token"]
		_, hasUUID := clash["uuid"]
		if hasToken && !hasUUID {
			// log.Printf("[SKIP][format/singbox] %q (%s): TUIC V4 (token-only) not supported", resolvedName, ptype)
			return
		}
	}

	// Convert
	var ob map[string]any
	switch ptype {
	case "vmess":
		ob = toSingboxVMess(clash, resolvedName)
	case "vless":
		ob = toSingboxVLESS(clash, resolvedName)
	case "trojan":
		ob = toSingboxTrojan(clash, resolvedName)
	case "ss":
		ob = toSingboxSS(clash, resolvedName)
	case "hysteria":
		ob = toSingboxHysteria(clash, resolvedName)
	case "hysteria2":
		ob = toSingboxHysteria2(clash, resolvedName)
	case "tuic":
		ob = toSingboxTUIC(clash, resolvedName)
	case "socks5":
		ob = toSingboxSOCKS(clash, resolvedName)
	case "http":
		ob = toSingboxHTTP(clash, resolvedName)
	case "anytls":
		ob = toSingboxAnyTLS(clash, resolvedName)
	default:
		// log.Printf("[SKIP][format/singbox] %q (%s): unsupported protocol", resolvedName, ptype)
		return
	}

	if ob != nil {
		g.items = append(g.items, ob)
	}
}

// Generate serialises all pushed outbounds as JSON.
//
// When config contains a non-empty Template string, the template is parsed as a
// full sing-box JSON configuration and the generator:
//   - keeps management outbounds from the template (see managementTypes in config.go),
//   - appends every pushed node tag to the "outbounds" list of every selector/urltest,
//   - assembles: [selector/urltest] + [pushed proxy outbounds] + [direct/other infra].
//
// When config is nil or Template is empty, a plain {"outbounds": [...]} document is emitted.
func (g *Generator) Generate(cfg format.FormatConfig) ([]byte, error) {
	c, err := parseConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("singbox generator: parse config: %w", err)
	}
	seenTags := make(map[string]bool)
	checkTag := func(ob map[string]any) error {
		tag, ok := ob["tag"].(string)
		if !ok || tag == "" {
			return fmt.Errorf("singbox generator: outbound without a string tag")
		}
		if seenTags[tag] {
			return fmt.Errorf("singbox generator: duplicate outbound tag %q", tag)
		}
		seenTags[tag] = true
		return nil
	}
	if c.Template == "" {
		for _, item := range g.items {
			if err := checkTag(item); err != nil {
				return nil, err
			}
		}
		items := g.items
		if items == nil {
			items = []map[string]any{}
		}
		out := map[string]any{
			"outbounds": items,
			// sing-box 1.12+ deprecates dialing a domain without an explicit
			// resolver, and 1.14 turns that into a startup error. ECH lookup
			// also needs DNS: the ECHConfigList lives in the HTTPS record.
			"dns": map[string]any{
				"servers": []any{
					map[string]any{"tag": "dns-local", "type": "udp", "server": "223.5.5.5"},
				},
				"final": "dns-local",
			},
			"route": map[string]any{"default_domain_resolver": "dns-local"},
		}
		data, err := json.Marshal(out)
		if err != nil {
			return nil, fmt.Errorf("singbox generator: json.Marshal: %w", err)
		}
		return data, nil
	}

	// Template mode: parse and inject.
	var doc map[string]any
	if err := json.Unmarshal([]byte(c.Template), &doc); err != nil {
		return nil, fmt.Errorf("singbox generator: parse template JSON: %w", err)
	}
	if doc == nil {
		return nil, fmt.Errorf("singbox generator: template is empty/null")
	}
	if raw := doc["route"]; raw != nil {
		route, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("singbox generator: template route must be a map")
		}
		if err := validateRouteShape(route); err != nil {
			return nil, err
		}
	}

	// Collect tags of all pushed proxy outbounds.
	nodeTags := make([]string, 0, len(g.items))
	for _, item := range g.items {
		if tag, ok := item["tag"].(string); ok && tag != "" {
			nodeTags = append(nodeTags, tag)
		}
	}

	// Separate template outbounds: routing outbounds are kept; proxy outbounds are discarded.
	var preProxy []any  // selector, urltest (reference proxies — come first)
	var postProxy []any // direct, dns, block, tun, etc. (come last)
	var firstRetained map[string]any
	firstRetainedType := ""

	rawObs, obsOK := doc["outbounds"].([]any)
	if doc["outbounds"] != nil && !obsOK {
		return nil, fmt.Errorf("singbox generator: template outbounds must be a list")
	}
	if obsOK {
		for i, raw := range rawObs {
			ob, ok := raw.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("singbox generator: template outbound %d must be a map", i)
			}
			obType, _ := ob["type"].(string)
			if managementTypes[obType] && firstRetained == nil {
				firstRetained = ob
				firstRetainedType = obType
			}
			if !managementTypes[obType] {
				continue // discard old proxy outbounds
			}
			if obType == "selector" || obType == "urltest" {
				if rawDefault, present := ob["default"]; present && rawDefault != nil {
					if _, ok := rawDefault.(string); !ok {
						return nil, fmt.Errorf("singbox generator: template outbound %d (%q) default must be a string", i, clashStr(ob, "tag"))
					}
				}
				// Append pushed node tags to this outbound's list.
				existing, ok := ob["outbounds"].([]any)
				if ob["outbounds"] != nil && !ok {
					return nil, fmt.Errorf("singbox generator: template outbound %d (%q) outbounds must be a list", i, clashStr(ob, "tag"))
				}
				for j, ref := range existing {
					if _, ok := ref.(string); !ok {
						return nil, fmt.Errorf("singbox generator: template outbound %d (%q) outbounds[%d] must be a string", i, clashStr(ob, "tag"), j)
					}
				}
				for _, t := range nodeTags {
					existing = append(existing, t)
				}
				ob["outbounds"] = existing
				preProxy = append(preProxy, ob)
			} else {
				postProxy = append(postProxy, ob)
			}
		}
	}

	// Build final outbounds: [selector/urltest] + [proxy items] + [direct/infra].
	finalObs := make([]any, 0, len(preProxy)+len(g.items)+len(postProxy))
	for _, ob := range preProxy {
		finalObs = append(finalObs, ob)
	}
	for _, item := range g.items {
		finalObs = append(finalObs, item)
	}
	for _, ob := range postProxy {
		finalObs = append(finalObs, ob)
	}

	// Check the assembled list so discarded template proxies cannot cause collisions.
	for _, raw := range finalObs {
		if err := checkTag(raw.(map[string]any)); err != nil {
			return nil, err
		}
	}

	doc["outbounds"] = finalObs
	// R18 B-6: without route.final, sing-box defaults to the first outbound.
	// Reordering must not silently move that implicit default away from the
	// template's first retained outbound; pin it explicitly instead.
	if firstRetained != nil && firstRetainedType != "selector" && firstRetainedType != "urltest" &&
		(len(preProxy) > 0 || len(g.items) > 0) {
		route, _ := doc["route"].(map[string]any)
		rawFinal, present := route["final"]
		if !present || rawFinal == nil {
			tag, _ := firstRetained["tag"].(string)
			if tag == "" {
				return nil, fmt.Errorf("singbox generator: template implicit default outbound has no tag")
			}
			if route == nil {
				route = make(map[string]any)
				doc["route"] = route
			}
			route["final"] = tag
		}
	}
	if err := validateOutboundReferences(doc, finalObs); err != nil {
		return nil, err
	}

	data, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("singbox generator: json.Marshal template: %w", err)
	}
	return data, nil
}

func validateRouteShape(route map[string]any) error {
	if rawFinal, present := route["final"]; present && rawFinal != nil {
		if _, ok := rawFinal.(string); !ok {
			return fmt.Errorf("singbox generator: template route.final must be a string")
		}
	}

	rawRules, present := route["rules"]
	if !present || rawRules == nil {
		return nil
	}
	rules, ok := rawRules.([]any)
	if !ok {
		return fmt.Errorf("singbox generator: template route.rules must be a list")
	}
	return validateRouteRules(rules, "route.rules")
}

func validateRouteRules(rules []any, path string) error {
	for i, rawRule := range rules {
		rule, ok := rawRule.(map[string]any)
		if !ok {
			return fmt.Errorf("singbox generator: template %s[%d] must be a map", path, i)
		}

		if rawOutbound, present := rule["outbound"]; present && rawOutbound != nil {
			if _, ok := rawOutbound.(string); !ok {
				return fmt.Errorf("singbox generator: template %s[%d].outbound must be a string", path, i)
			}
		}

		rawNested, present := rule["rules"]
		if !present || rawNested == nil {
			continue
		}
		nested, ok := rawNested.([]any)
		if !ok {
			return fmt.Errorf("singbox generator: template %s[%d].rules must be a list", path, i)
		}
		if err := validateRouteRules(nested, fmt.Sprintf("%s[%d].rules", path, i)); err != nil {
			return err
		}
	}
	return nil
}

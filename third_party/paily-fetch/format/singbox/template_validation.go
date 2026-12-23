package singbox

import "fmt"

// validateOutboundReferences checks the assembled document, not discarded proxies.
// Reference fields that are present must be non-empty strings naming an
// existing outbound tag; JSON null counts as absent, matching the template
// shape checks in the generator.
func validateOutboundReferences(doc map[string]any, outbounds []any) error {
	tags := make(map[string]bool, len(outbounds))
	for i, raw := range outbounds {
		ob, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("singbox generator: outbound[%d] is not a map", i)
		}
		if tag := clashStr(ob, "tag"); tag != "" {
			tags[tag] = true
		}
	}
	check := func(tag, referrer string) error {
		if !tags[tag] {
			return fmt.Errorf("singbox generator: dangling outbound tag %q referenced by %s", tag, referrer)
		}
		return nil
	}
	checkField := func(m map[string]any, key, referrer string) error {
		raw, present := m[key]
		if !present || raw == nil {
			return nil
		}
		tag, ok := raw.(string)
		if !ok || tag == "" {
			return fmt.Errorf("singbox generator: invalid outbound reference at %s", referrer)
		}
		return check(tag, referrer)
	}
	for _, raw := range outbounds {
		ob := raw.(map[string]any)
		referrer := fmt.Sprintf("outbound %q", clashStr(ob, "tag"))
		if err := checkField(ob, "detour", referrer+".detour"); err != nil {
			return err
		}
		kind := clashStr(ob, "type")
		if kind != "selector" && kind != "urltest" {
			continue
		}
		rawRefs, present := ob["outbounds"]
		if !present || rawRefs == nil {
			return fmt.Errorf("singbox generator: empty outbounds in %s", referrer)
		}
		refs, ok := rawRefs.([]any)
		if !ok {
			return fmt.Errorf("singbox generator: invalid outbounds in %s", referrer)
		}
		if len(refs) == 0 {
			return fmt.Errorf("singbox generator: empty outbounds in %s", referrer)
		}
		for i, ref := range refs {
			tag, ok := ref.(string)
			if !ok || tag == "" {
				return fmt.Errorf("singbox generator: invalid outbound reference at %s.outbounds[%d]", referrer, i)
			}
			if err := check(tag, fmt.Sprintf("%s.outbounds[%d]", referrer, i)); err != nil {
				return err
			}
		}
		if err := checkField(ob, "default", referrer+".default"); err != nil {
			return err
		}
	}
	var route map[string]any
	if raw, present := doc["route"]; present && raw != nil {
		var ok bool
		route, ok = raw.(map[string]any)
		if !ok {
			return fmt.Errorf("singbox generator: route is not a map")
		}
	}
	if err := checkField(route, "final", "route.final"); err != nil {
		return err
	}
	var checkRules func([]any, string) error
	checkRules = func(rules []any, path string) error {
		for i, raw := range rules {
			rule, ok := raw.(map[string]any)
			if !ok {
				return fmt.Errorf("singbox generator: %s[%d] is not a map", path, i)
			}
			referrer := fmt.Sprintf("%s[%d]", path, i)
			if err := checkField(rule, "outbound", referrer+".outbound"); err != nil {
				return err
			}
			if nestedRaw, present := rule["rules"]; present && nestedRaw != nil {
				nested, ok := nestedRaw.([]any)
				if !ok {
					return fmt.Errorf("singbox generator: %s.rules is not a list", referrer)
				}
				if err := checkRules(nested, referrer+".rules"); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if rawRules, present := route["rules"]; present && rawRules != nil {
		rules, ok := rawRules.([]any)
		if !ok {
			return fmt.Errorf("singbox generator: route.rules is not a list")
		}
		if err := checkRules(rules, "route.rules"); err != nil {
			return err
		}
	}
	var dns map[string]any
	if raw, present := doc["dns"]; present && raw != nil {
		var ok bool
		dns, ok = raw.(map[string]any)
		if !ok {
			return fmt.Errorf("singbox generator: dns is not a map")
		}
	}
	if rawServers, present := dns["servers"]; present && rawServers != nil {
		servers, ok := rawServers.([]any)
		if !ok {
			return fmt.Errorf("singbox generator: dns.servers is not a list")
		}
		for i, raw := range servers {
			server, ok := raw.(map[string]any)
			if !ok {
				return fmt.Errorf("singbox generator: dns.servers[%d] is not a map", i)
			}
			if err := checkField(server, "detour", fmt.Sprintf("dns.servers[%d].detour", i)); err != nil {
				return err
			}
		}
	}
	return nil
}

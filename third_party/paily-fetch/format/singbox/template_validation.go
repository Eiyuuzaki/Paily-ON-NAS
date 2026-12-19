package singbox

import "fmt"

// validateOutboundReferences checks the assembled document, not discarded proxies.
func validateOutboundReferences(doc map[string]any, outbounds []any) error {
	tags := make(map[string]bool, len(outbounds))
	for _, raw := range outbounds {
		if ob, ok := raw.(map[string]any); ok {
			if tag := clashStr(ob, "tag"); tag != "" {
				tags[tag] = true
			}
		}
	}
	check := func(tag, referrer string) error {
		if !tags[tag] {
			return fmt.Errorf("singbox generator: dangling outbound tag %q referenced by %s", tag, referrer)
		}
		return nil
	}
	for _, raw := range outbounds {
		ob, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		kind := clashStr(ob, "type")
		if kind != "selector" && kind != "urltest" {
			continue
		}
		referrer := fmt.Sprintf("outbound %q", clashStr(ob, "tag"))
		refs, _ := ob["outbounds"].([]any)
		if len(refs) == 0 {
			return fmt.Errorf("singbox generator: empty outbounds in %s", referrer)
		}
		for i, ref := range refs {
			if tag, ok := ref.(string); ok {
				if err := check(tag, fmt.Sprintf("%s.outbounds[%d]", referrer, i)); err != nil {
					return err
				}
			}
		}
		if tag := clashStr(ob, "default"); tag != "" {
			if err := check(tag, referrer+".default"); err != nil {
				return err
			}
		}
	}
	route := clashMap(doc, "route")
	if tag := clashStr(route, "final"); tag != "" {
		if err := check(tag, "route.final"); err != nil {
			return err
		}
	}
	var checkRules func([]any, string) error
	checkRules = func(rules []any, path string) error {
		for i, raw := range rules {
			rule, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			referrer := fmt.Sprintf("%s[%d]", path, i)
			if tag := clashStr(rule, "outbound"); tag != "" {
				if err := check(tag, referrer+".outbound"); err != nil {
					return err
				}
			}
			if nested, ok := rule["rules"].([]any); ok {
				if err := checkRules(nested, referrer+".rules"); err != nil {
					return err
				}
			}
		}
		return nil
	}
	rules, _ := route["rules"].([]any)
	return checkRules(rules, "route.rules")
}

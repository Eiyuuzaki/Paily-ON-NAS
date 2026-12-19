package singbox

import "strings"

// transportStrings accepts both scalar and list forms without dropping entries.
func transportStrings(value any) ([]string, bool) {
	switch value := value.(type) {
	case nil:
		return nil, true
	case string:
		return []string{value}, true
	case []string:
		return value, true
	case []any:
		result := make([]string, 0, len(value))
		for _, item := range value {
			s, ok := item.(string)
			if !ok {
				return nil, false
			}
			result = append(result, s)
		}
		return result, true
	default:
		return nil, false
	}
}

func sbHTTPTransport(opts map[string]any) (map[string]any, bool) {
	t := map[string]any{"type": "http"}
	if method := clashStr(opts, "method"); method != "" {
		t["method"] = method
	}
	paths, ok := transportStrings(opts["path"])
	// Multiple alternative paths have no faithful sing-box equivalent.
	if !ok || len(paths) > 1 {
		return nil, false
	}
	if len(paths) == 1 && paths[0] != "" {
		t["path"] = paths[0]
	}
	headers := map[string]any{}
	for key, value := range clashMap(opts, "headers") {
		if strings.EqualFold(key, "Host") {
			hosts, ok := transportStrings(value)
			if !ok {
				return nil, false
			}
			if len(hosts) > 0 {
				t["host"] = hosts
			}
			continue
		}
		headers[key] = value
	}
	if len(headers) > 0 {
		t["headers"] = headers
	}
	return t, true
}

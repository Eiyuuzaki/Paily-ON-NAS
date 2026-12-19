package singbox

import (
	"net/url"
	"strconv"
	"strings"
)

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

func normalizedHeaders(value any) (any, bool) {
	switch value := value.(type) {
	case string:
		return value, true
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
				continue
			}
			if len(hosts) > 0 {
				t["host"] = hosts
			}
			continue
		}
		headers[key] = value
	}
	if len(headers) > 0 {
		normalizedHeadersMap := map[string]any{}
		for key, value := range headers {
			normalized, ok := normalizedHeaders(value)
			if !ok {
				continue
			}
			normalizedHeadersMap[key] = normalized
		}
		if len(normalizedHeadersMap) > 0 {
			t["headers"] = normalizedHeadersMap
		}
	}
	return t, true
}

// wsPathAndEarlyData strips an xray-style ?ed=N early-data hint from a ws
// path, returning the cleaned path and the parsed early-data size (0 when
// the path carries no hint). The clash map is never mutated: callers pass
// the hint to applyWSEarlyData as a default. Malformed hints report false.
func wsPathAndEarlyData(path string) (string, int, bool) {
	parsed, err := url.Parse(path)
	if err != nil {
		return "", 0, false
	}
	query := parsed.Query()
	values, hasED := query["ed"]
	if !hasED {
		return path, 0, true
	}
	if len(values) != 1 {
		return "", 0, false
	}
	n, err := strconv.Atoi(values[0])
	if err != nil || n <= 0 {
		return "", 0, false
	}
	query.Del("ed")
	parsed.RawQuery = query.Encode()
	return parsed.String(), n, true
}

// applyWSEarlyData emits max_early_data / early_data_header_name for a ws
// transport. edDefault is the ?ed= hint parsed from the path; it fills in
// when max-early-data is absent or invalid, and a hinted node without an explicit
// header name gets mihomo's Sec-WebSocket-Protocol default.
func applyWSEarlyData(t map[string]any, opts map[string]any, edDefault int) bool {
	max := edDefault
	if raw, exists := opts["max-early-data"]; exists && raw != nil {
		// Invalid optional overrides must not erase a valid path hint.
		if value, ok := integerValue(raw); ok && value >= 0 {
			max = value
		}
	}
	if max > 0 {
		t["max_early_data"] = max
	}
	name := clashStr(opts, "early-data-header-name")
	if name == "" && edDefault > 0 {
		name = "Sec-WebSocket-Protocol"
	}
	if name != "" {
		t["early_data_header_name"] = name
	}
	return true
}

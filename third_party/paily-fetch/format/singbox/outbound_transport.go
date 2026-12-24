package singbox

import (
	"math"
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

// normalizedHeaderEntry additionally requires a valid HTTP token header
// name (R16 B-14); invalid entries drop only that header.
func normalizedHeaderEntry(key string, value any) (any, bool) {
	if key == "" {
		return nil, false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || strings.ContainsRune("!#$%&'*+-.^_`|~", rune(c))) {
			return nil, false
		}
	}
	return normalizedHeaders(value)
}

func normalizedHeaders(value any) (any, bool) {
	validValue := func(s string) bool {
		for _, r := range s {
			if (r < 0x20 && r != '\t') || r == 0x7f {
				return false
			}
		}
		return true
	}
	switch value := value.(type) {
	case string:
		return value, validValue(value)
	case []string:
		for _, s := range value {
			if !validValue(s) {
				return nil, false
			}
		}
		return value, true
	case []any:
		result := make([]string, 0, len(value))
		for _, item := range value {
			s, ok := item.(string)
			if !ok {
				return nil, false
			}
			if !validValue(s) {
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
	hostKeys := sbHostHeaderKeys(clashMap(opts, "headers"))
	for _, key := range hostKeys {
		hosts, ok := transportStrings(clashMap(opts, "headers")[key])
		if !ok || len(hosts) == 0 {
			continue
		}
		for _, host := range hosts {
			for _, r := range host {
				if r < 0x20 || r == 0x7f {
					return nil, false
				}
			}
		}
		t["host"] = hosts
		break
	}

	for key, value := range clashMap(opts, "headers") {
		if strings.EqualFold(key, "Host") {
			continue
		}
		headers[key] = value
	}
	if len(headers) > 0 {
		normalizedHeadersMap := map[string]any{}
		for key, value := range headers {
			normalized, ok := normalizedHeaderEntry(key, value)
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

// wsPathAndEarlyData strips xray-style ed query segments from a ws path.
// It edits the query text directly so other parameters keep their byte
// spelling and order; query.Encode would reorder keys and rewrite escapes,
// which can invalidate signed parameters. Invalid paths are kept as-is, and
// malformed or ambiguous ed hints are ignored because ed is only a client
// hint with no server-side meaning.
func wsPathAndEarlyData(path string) (string, int) {
	_, err := url.Parse(path)
	if err != nil {
		return path, 0
	}

	queryStart := strings.IndexByte(path, '?')
	fragmentStart := strings.IndexByte(path, '#')
	if queryStart < 0 || (fragmentStart >= 0 && fragmentStart < queryStart) {
		return path, 0
	}
	queryEnd := len(path)
	if fragmentStart > queryStart {
		queryEnd = fragmentStart
	}

	segments := strings.Split(path[queryStart+1:queryEnd], "&")
	kept := make([]string, 0, len(segments))
	edCount, edValue := 0, ""
	for _, segment := range segments {
		key, value := segment, ""
		if equal := strings.IndexByte(segment, '='); equal >= 0 {
			key, value = segment[:equal], segment[equal+1:]
		}
		if key == "ed" {
			edCount++
			edValue = value
			continue
		}
		kept = append(kept, segment)
	}
	if edCount == 0 {
		return path, 0
	}

	edDefault := 0
	if edCount == 1 {
		if decoded, err := url.QueryUnescape(edValue); err == nil {
			// Keep the hint representable as int on 32-bit platforms.
			if n, err := strconv.ParseUint(decoded, 10, 31); err == nil && n > 0 {
				edDefault = int(n)
			}
		}
	}

	cleaned := path[:queryStart]
	if len(kept) > 0 {
		cleaned += "?" + strings.Join(kept, "&")
	}
	cleaned += path[queryEnd:]
	return cleaned, edDefault
}

// applyWSEarlyData emits max_early_data / early_data_header_name for a ws
// transport. edDefault is the ?ed= hint parsed from the path; it fills in
// when max-early-data is absent or invalid, and a hinted node without an explicit
// header name gets mihomo's Sec-WebSocket-Protocol default.
func applyWSEarlyData(t map[string]any, opts map[string]any, edDefault int) bool {
	max := edDefault
	if raw, exists := opts["max-early-data"]; exists && raw != nil {
		// Invalid optional overrides must not erase a valid path hint.
		if value, ok := integerValue(raw); ok && value >= 0 && value <= math.MaxInt32 {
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
		if _, ok := normalizedHeaderEntry(name, ""); !ok {
			return false
		}
		t["early_data_header_name"] = name
	}
	return true
}

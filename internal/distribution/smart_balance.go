package distribution

import (
	"sort"
	"strings"
)

// csvSet parses a comma-separated config value into a set (blank items trimmed).
func csvSet(s string) map[string]bool {
	out := make(map[string]bool)
	for _, part := range strings.Split(s, ",") {
		if t := strings.TrimSpace(part); t != "" {
			out[t] = true
		}
	}
	return out
}

// csvSetUpper parses a comma-separated config value into a set with each item
// folded to upper case. Region comparisons use normalized upper-case codes.
func csvSetUpper(s string) map[string]bool {
	return csvSet(strings.ToUpper(s))
}

// csvSetLower parses a comma-separated config value into a set with each item
// folded to lower case. SNI comparisons use normalizeSNI's lower-case spelling.
func csvSetLower(s string) map[string]bool {
	return csvSet(strings.ToLower(s))
}

// sortedKeys returns a set's keys in ascending order for deterministic output.
func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

package distribution

import "strconv"

// uniqueName reserves names at push time: selected nodes, port variants and
// standalone exits share the client's single proxy-name namespace (D-03).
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

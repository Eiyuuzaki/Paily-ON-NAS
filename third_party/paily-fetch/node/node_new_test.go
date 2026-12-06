package node

import "testing"

// A missing name gets a placeholder in the copy. The caller's map is left as
// it was, and Name() reports the same name the map carries.
func TestNewKeepsCallerMapAndReportsPlaceholderName(t *testing.T) {
	raw := map[string]any{"type": "vless", "server": "203.0.113.1"}
	n, err := New(raw)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, mutated := raw["name"]; mutated {
		t.Fatalf("New wrote into the caller's map: %v", raw)
	}
	if n.Name() != "node" || n.ClashMap()["name"] != "node" {
		t.Fatalf("name = %q, map name = %v; want both to be the placeholder", n.Name(), n.ClashMap()["name"])
	}
}

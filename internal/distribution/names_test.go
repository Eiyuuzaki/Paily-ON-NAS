package distribution

import (
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/format/clash"
	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
)

func TestUniqueName(t *testing.T) {
	taken := map[string]struct{}{
		"entry":     {},
		"entry (2)": {},
	}
	tests := []struct {
		name string
		want string
	}{
		{name: "node", want: "node"},
		{name: "node", want: "node (2)"},
		{name: "node", want: "node (3)"},
		{name: "entry", want: "entry (3)"},
		{name: "node (8443)", want: "node (8443)"},
		{name: "node (8443)", want: "node (8443) (2)"},
		{name: "node (2)", want: "node (2) (2)"},
	}
	for _, tt := range tests {
		got := uniqueName(tt.name, taken)
		if got != tt.want {
			t.Fatalf("uniqueName(%q) = %q, want %q", tt.name, got, tt.want)
		}
		if _, exists := taken[got]; !exists {
			t.Fatalf("returned name %q was not reserved", got)
		}
	}
}

func TestUniqueNameReservesClashFallbackMembers(t *testing.T) {
	taken := map[string]struct{}{
		"entry": {},
	}
	logicalName := uniqueName("node", taken)

	proxy, err := node.New(map[string]any{
		"name":   "node",
		"type":   "vless",
		"server": "node.example",
		"port":   443,
		"uuid":   "00000000-0000-0000-0000-000000000001",
	})
	if err != nil {
		t.Fatal(err)
	}

	var generator clash.Generator
	memberNames := generator.PushFallback(proxy, logicalName, []string{
		"93.184.216.1",
		"93.184.216.2",
	})
	for _, memberName := range memberNames {
		taken[memberName] = struct{}{}
	}

	if got := uniqueName("node · 主力", taken); got != "node · 主力 (2)" {
		t.Fatalf("uniqueName returned %q, want %q", got, "node · 主力 (2)")
	}
}

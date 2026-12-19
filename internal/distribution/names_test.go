package distribution

import "testing"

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

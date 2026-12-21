package handler

import "testing"

func TestValidateDistributeFilterA13(t *testing.T) {
	tests := []struct {
		name       string
		value      string
		wantValue  string
		wantError  bool
	}{
		{name: "spaces are cleared", value: "   ", wantValue: ""},
		{name: "tab is cleared", value: "\t", wantValue: ""},
		{name: "empty value remains empty", value: "", wantValue: ""},
		{name: "valid expression is preserved", value: "true", wantValue: "true"},
		{name: "invalid expression is unchanged", value: "(", wantValue: "(", wantError: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			incoming := map[string]string{"node_distribute_filter": tc.value}
			err := validateDistributeFilter(incoming)

			if (err != nil) != tc.wantError {
				t.Fatalf("validateDistributeFilter() error = %v, wantError %t", err, tc.wantError)
			}
			if got := incoming["node_distribute_filter"]; got != tc.wantValue {
				t.Fatalf("node_distribute_filter = %q, want %q", got, tc.wantValue)
			}
		})
	}

	t.Run("missing key is unchanged", func(t *testing.T) {
		incoming := map[string]string{"other": "value"}
		if err := validateDistributeFilter(incoming); err != nil {
			t.Fatalf("validateDistributeFilter() error = %v, want nil", err)
		}
		if _, ok := incoming["node_distribute_filter"]; ok {
			t.Fatal("node_distribute_filter was added to the map")
		}
	})
}

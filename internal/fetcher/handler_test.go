package fetcher

import (
	"encoding/json"
	"testing"
)

func TestInt64Value(t *testing.T) {
	if got := int64Value(nil); got != 0 {
		t.Fatalf("int64Value(nil) = %d, want 0", got)
	}
	v := int64(-42)
	if got := int64Value(&v); got != -42 {
		t.Fatalf("int64Value(-42) = %d, want -42", got)
	}
}

func TestMarshalNodes(t *testing.T) {
	if got := marshalNodes(nil); got != nil {
		t.Fatalf("marshalNodes(nil) = %#v, want nil", got)
	}

	nodes := []map[string]interface{}{
		{"name": "a", "port": float64(443)},
		nil,
	}
	got := marshalNodes(&nodes)
	if len(got) != 2 {
		t.Fatalf("marshalNodes returned %d items, want 2", len(got))
	}
	var decoded []map[string]interface{}
	for i, raw := range got {
		var one map[string]interface{}
		if err := json.Unmarshal(raw, &one); err != nil {
			t.Fatalf("item %d is not valid JSON: %v", i, err)
		}
		decoded = append(decoded, one)
	}
	if decoded[0]["name"] != "a" || decoded[0]["port"] != float64(443) {
		t.Fatalf("first decoded node = %#v", decoded[0])
	}
	if decoded[1] != nil {
		t.Fatalf("second decoded node = %#v, want nil", decoded[1])
	}
}

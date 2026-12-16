package fetcher

import (
	"encoding/json"
	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/google/uuid"
	"testing"
)

func TestFetchSnapshotRequiresExplicitEmptyResult(t *testing.T) {
	for _, tc := range []struct {
		fields string
		valid  bool
	}{
		{`"success":true`, false}, {`"success":true,"node_count":3`, false},
		{`"success":true,"node_count":0`, true}, {`"success":true,"nodes":[]`, true},
		{`"success":true,"nodes":[null]`, false}, {`"success":true,"nodes":[{"type":"http"}],"node_count":0`, false},
		{`"success":false`, true},
	} {
		var r api.FetchResult
		if err := json.Unmarshal([]byte(`{"source_id":"`+uuid.NewString()+`",`+tc.fields+`}`), &r); err != nil {
			t.Fatal(err)
		}
		if got := validSnapshot(r); got != tc.valid {
			t.Errorf("%s: accepted=%v", tc.fields, got)
		}
	}
}

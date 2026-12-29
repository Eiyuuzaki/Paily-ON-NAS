package migrate

import (
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
)

func TestFilterMachineConfigs(t *testing.T) {
	in := []model.Config{
		{Key: "subscribe_token", Value: "keep"},
		{Key: "extaccess_public_host", Value: "keep.example.com"},
		{Key: "dist_max_nodes", Value: "200"},
		{Key: "cf_exhausted_ids", Value: "drop"},
		{Key: "check_urgent_ids", Value: "drop"},
		{Key: "cf_usage_account", Value: "drop"},
		{Key: "cf_retest_claim_x", Value: "drop"},
	}
	got := filterMachineConfigs(in)
	if len(got) != 3 {
		t.Fatalf("kept %d configs, want 3: %+v", len(got), got)
	}
	for _, c := range got {
		if c.Value == "drop" {
			t.Fatalf("machine config %q migrated", c.Key)
		}
	}
}

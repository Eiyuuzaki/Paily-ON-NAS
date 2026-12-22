package migrate

import (
	"slices"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
)

func TestConfigConflictsRenamedConfigAliases(t *testing.T) {
	aliases := []struct {
		oldKey string
		newKey string
	}{
		{"max_distribute", "dist_max_nodes"},
		{"region_other_max", "dist_region_other_max"},
		{"profile_update_interval", "dist_profile_update_interval"},
	}
	for _, alias := range aliases {
		t.Run(alias.oldKey, func(t *testing.T) {
			old80 := model.Config{Key: alias.oldKey, Value: "80"}
			new80 := model.Config{Key: alias.newKey, Value: "80"}
			old200 := model.Config{Key: alias.oldKey, Value: "200"}
			new200 := model.Config{Key: alias.newKey, Value: "200"}
			tests := []struct {
				name     string
				src      []model.Config
				dst      []model.Config
				conflict bool
			}{
				{"old_to_new_different", []model.Config{old80}, []model.Config{new200}, true},
				{"new_to_old_different", []model.Config{new80}, []model.Config{old200}, true},
				{"old_to_new_equal", []model.Config{old80}, []model.Config{new80}, false},
				{"new_to_old_equal", []model.Config{new80}, []model.Config{old80}, false},
				{"source_aliases_different", []model.Config{old80, new200}, nil, true},
				{"source_aliases_different_reversed", []model.Config{new200, old80}, nil, true},
				{"source_aliases_equal", []model.Config{old80, new80}, nil, false},
				{"source_aliases_equal_reversed", []model.Config{new80, old80}, nil, false},
				{"target_aliases_different", []model.Config{new80}, []model.Config{old200, new80}, true},
				{"target_aliases_different_reversed", []model.Config{new80}, []model.Config{new80, old200}, true},
				{"target_only", nil, []model.Config{old80, new200}, false},
			}
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					var want []string
					if tt.conflict {
						want = []string{alias.newKey}
					}
					if got := configConflicts(tt.src, tt.dst); !slices.Equal(got, want) {
						t.Fatalf("configConflicts() = %v, want %v", got, want)
					}
				})
			}
		})
	}
}

func TestConfigConflictsRenamedConfigKeysSortedAndUnique(t *testing.T) {
	src := []model.Config{
		{Key: "region_other_max", Value: "80"},
		{Key: "dist_region_other_max", Value: "200"},
		{Key: "profile_update_interval", Value: "80"},
		{Key: "dist_profile_update_interval", Value: "200"},
		{Key: "max_distribute", Value: "80"},
		{Key: "dist_max_nodes", Value: "200"},
	}
	dst := []model.Config{
		{Key: "dist_max_nodes", Value: "300"},
		{Key: "dist_region_other_max", Value: "300"},
		{Key: "dist_profile_update_interval", Value: "300"},
	}
	want := []string{
		"dist_max_nodes",
		"dist_profile_update_interval",
		"dist_region_other_max",
	}
	if got := configConflicts(src, dst); !slices.Equal(got, want) {
		t.Fatalf("configConflicts() = %v, want %v", got, want)
	}
}

func TestConfigConflictsRenamedConfigUnrelatedKeys(t *testing.T) {
	src := []model.Config{
		{Key: "ordinary", Value: "80"},
		{Key: "source_only", Value: "80"},
	}
	dst := []model.Config{
		{Key: "ordinary", Value: "200"},
		{Key: "target_only", Value: "200"},
	}
	if got := configConflicts(src, dst); !slices.Equal(got, []string{"ordinary"}) {
		t.Fatalf("configConflicts() = %v, want [ordinary]", got)
	}
	dst[0].Value = "80"
	if got := configConflicts(src, dst); len(got) != 0 {
		t.Fatalf("configConflicts() = %v, want no conflicts", got)
	}
}

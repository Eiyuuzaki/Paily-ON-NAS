package naming

import (
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
)

// The seeded node_name_template must be the naming package's own default.
// template() only falls back to defaultTemplate when the row is missing or
// empty, so a stale seed silently pins every node name to the old format
// (this is how the speed tag and the relay "R" never reached production).
func TestSeedTemplateMatchesDefault(t *testing.T) {
	seed, ok := model.DefaultConfigs["node_name_template"]
	if !ok {
		t.Fatal("node_name_template is not seeded")
	}
	if seed != defaultTemplate {
		t.Fatalf("seeded node_name_template drifted from naming.defaultTemplate:\n seed:    %s\n default: %s", seed, defaultTemplate)
	}
}

package migrate

import (
	"slices"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/google/uuid"
)

// Cross-ID rows with different portable configuration still conflict; only
// fully equivalent cross-ID rows are skipped (audit R15/C-06).
func TestCompareSourcesCrossIDConfigConflictR15C06(t *testing.T) {
	base := model.Source{ID: uuid.New(), Type: "subscribe", Content: "https://example.invalid/a", Status: "active"}
	cross := base
	cross.ID = uuid.New()
	cross.Priority = base.Priority + 1

	conflicts, skipped := compareSources([]model.Source{cross}, []model.Source{base})
	if !slices.Equal(conflicts, []string{cross.ID.String()}) || len(skipped) != 0 {
		t.Fatalf("cross-ID config mismatch: conflicts=%v skipped=%v", conflicts, skipped)
	}
}

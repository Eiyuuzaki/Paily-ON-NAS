package fetcher

import (
	"testing"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"
)

func TestValidSnapshotRejectsNegativeCountOnFailure(t *testing.T) {
	count := -1
	result := api.FetchResult{
		SourceId:  openapi_types.UUID(uuid.New()),
		Success:   false,
		NodeCount: &count,
	}
	if validSnapshot(result) {
		t.Fatal("failed snapshot with a negative node count must be rejected")
	}
}

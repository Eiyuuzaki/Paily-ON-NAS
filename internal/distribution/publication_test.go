package distribution

import (
	"errors"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
	"github.com/google/uuid"
)

type selectionPublicationRecorder struct {
	calls  int
	served map[uuid.UUID]struct{}
}

func (r *selectionPublicationRecorder) RecordDistributionSelection(served map[uuid.UUID]struct{}) {
	r.calls++
	r.served = make(map[uuid.UUID]struct{}, len(served))
	for id := range served {
		r.served[id] = struct{}{}
	}
}

func TestRenderedSelectionExcludesSkippedEntries(t *testing.T) {
	good := bucketEntry(t, "secure-HK", "192.0.2.101", false, 0.90)
	good.ID = uuid.MustParse("00000000-0000-0000-0000-000000000001")

	echFailed := *good
	echFailed.ID = uuid.MustParse("00000000-0000-0000-0000-000000000002")

	unrenderable := *good
	unrenderable.ID = uuid.MustParse("00000000-0000-0000-0000-000000000003")
	unrenderable.ProxyNode = nil

	rendered := make(map[uuid.UUID]struct{})
	recordRenderedEntry(rendered, nil, nil)
	recordRenderedEntry(rendered, &unrenderable, nil)
	recordRenderedEntry(rendered, &echFailed, errors.New("ECH render failed"))
	recordRenderedEntry(rendered, good, nil)
	recordRenderedEntry(rendered, good, nil)

	if len(rendered) != 1 {
		t.Fatalf("collected %d IDs, want one successfully pushed entry", len(rendered))
	}
	if _, exists := rendered[good.ID]; !exists {
		t.Fatal("successfully pushed entry missing from rendered set")
	}
}

func TestGenerationFailurePreservesPublishedSelection(t *testing.T) {
	oldID := uuid.MustParse("00000000-0000-0000-0000-000000000011")
	newID := uuid.MustParse("00000000-0000-0000-0000-000000000012")
	recorder := &selectionPublicationRecorder{
		served: map[uuid.UUID]struct{}{oldID: {}},
	}
	rendered := map[uuid.UUID]struct{}{newID: {}}

	publishRenderedSelection(recorder, rendered, errors.New("generate failed"))
	if recorder.calls != 0 {
		t.Fatalf("failed generation published %d times", recorder.calls)
	}
	if _, exists := recorder.served[oldID]; !exists || len(recorder.served) != 1 {
		t.Fatal("failed generation replaced the last good selection")
	}

	publishRenderedSelection(recorder, rendered, nil)
	if recorder.calls != 1 {
		t.Fatalf("successful generation published %d times, want one", recorder.calls)
	}
	if _, exists := recorder.served[newID]; !exists || len(recorder.served) != 1 {
		t.Fatal("successful generation did not publish the rendered selection")
	}
}

func TestPublishRenderedSelectionWithoutCache(t *testing.T) {
	publishRenderedSelection(nil, nil, nil)
}

// Keep the collector's entry type tied to the cache row used by the handler.
var _ = (*cache.NodeCacheEntry)(nil)

package distribution

import (
	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
	"github.com/google/uuid"
)

type distributionSelectionRecorder interface {
	RecordDistributionSelection(map[uuid.UUID]struct{})
}

// recordRenderedEntry is called after the primary proxy push. Port variants
// share its ID and must not expand the checker coverage set.
func recordRenderedEntry(rendered map[uuid.UUID]struct{}, entry *cache.NodeCacheEntry, renderErr error) {
	if entry == nil || entry.ProxyNode == nil || renderErr != nil {
		return
	}
	rendered[entry.ID] = struct{}{}
}

// publishRenderedSelection leaves the last delivered set intact on generation
// failure; selection alone does not establish checker coverage (C-L19).
func publishRenderedSelection(recorder distributionSelectionRecorder, rendered map[uuid.UUID]struct{}, generateErr error) {
	if recorder == nil || generateErr != nil {
		return
	}
	recorder.RecordDistributionSelection(rendered)
}

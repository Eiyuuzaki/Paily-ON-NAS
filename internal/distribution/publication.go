package distribution

import (
	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
	"github.com/google/uuid"
)

type distributionSelectionRecorder interface {
	RecordDistributionSelection(map[uuid.UUID]struct{})
}

// recordRenderedEntry records an entry only when the generator accepted it.
// For synchronous generators acceptance is an EntryCount increase at Push;
// for deferred link encoders acceptance is decided after Generate through
// recordEmittedNames. Port variants share the primary entry ID.
func recordRenderedEntry(rendered map[uuid.UUID]struct{}, entry *cache.NodeCacheEntry, accepted bool) {
	if entry == nil || entry.ProxyNode == nil || !accepted {
		return
	}
	rendered[entry.ID] = struct{}{}
}

// recordEmittedNames maps actually-emitted output names back to entry IDs
// for deferred encoders (links/base64): an entry counts as served only if
// its primary or a port variant really encoded (friend item 09 tail).
func recordEmittedNames(rendered map[uuid.UUID]struct{}, candidates map[string]uuid.UUID, emitted []string) {
	for _, name := range emitted {
		if id, ok := candidates[name]; ok {
			rendered[id] = struct{}{}
		}
	}
}

// publishRenderedSelection leaves the last delivered set intact on generation
// failure; selection alone does not establish checker coverage (C-L19).
func publishRenderedSelection(recorder distributionSelectionRecorder, rendered map[uuid.UUID]struct{}, generateErr error) {
	if recorder == nil || generateErr != nil {
		return
	}
	recorder.RecordDistributionSelection(rendered)
}

package distribution

import (
	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
)

type distributionSelectionRecorder interface {
	RecordDistributionSelection(map[uuid.UUID]struct{})
}

// counterAccepted reports whether a synchronous generator accepted a push,
// judged by its EntryCount increase. A generator without EntryCount offers
// no emission evidence, so nothing counts as served through it.
func counterAccepted(counter interface{ EntryCount() int }, before int) bool {
	return counter != nil && counter.EntryCount() > before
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

// publishRenderedSelection leaves the last delivered set intact on
// generation failure; selection alone does not establish checker
// coverage (C-L19). An empty rendered set never publishes: with a
// non-empty selection it is a recording failure (F1-9), and with an
// empty selection it carries no coverage signal — either way it must
// not wipe the set the checker schedules speed probes from, which a
// narrow filtered request used to do (reaudit5 L1). The recorder
// unions with expiry, so coverage decays on its own.
func publishRenderedSelection(recorder distributionSelectionRecorder, rendered map[uuid.UUID]struct{}, selectedCount int, generateErr error) {
	if recorder == nil || generateErr != nil {
		return
	}
	if len(rendered) == 0 {
		if selectedCount > 0 {
			log.Warn().Int("selected", selectedCount).
				Msg("distribution: rendered selection empty despite selection; keeping previous coverage set")
		}
		return
	}
	recorder.RecordDistributionSelection(rendered)
}

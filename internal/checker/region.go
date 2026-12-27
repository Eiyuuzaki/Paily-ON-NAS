package checker

// Region derivation and sibling propagation.
//
// Extracted from handler.go, which had grown to 1,344 lines covering the probe
// set, region inference, scoring, AI gating and cache triggers. The split is a
// pure move: no behaviour changed, and the region tests that already existed
// (region_propagation_test.go, region_propagation_skip_test.go) still pin it.
//
// Region describes the EXIT, never the entry. The entry IP decides routing and
// throughput only, so evidence that observed where traffic actually left
// outranks evidence about where it entered — except for a Worker, which
// terminates the request at the edge it accepted it on.

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/entryip"
	"github.com/Eiyuuzaki/paily-on-nas/internal/filter"
	"github.com/Eiyuuzaki/paily-on-nas/internal/naming"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

type regionProbeRow struct {
	ID        uuid.UUID `gorm:"column:id"`
	RawServer string    `gorm:"column:raw_server"`
	SNI       string    `gorm:"column:sni"`
	Port      int       `gorm:"column:port"`
	Protocol  string    `gorm:"column:protocol"`
}

// regionBackendKey identifies the backend behind an entry address. Nodes that
// share an IP can still reach different backends through SNI, port or protocol.
// RegionIdentity is the backend identity captured with submitted region
// evidence, so a later identity change cannot inherit the old backend's
// region (R15/A-11). Exported fields keep the queued payload JSON-safe.
type RegionIdentity struct {
	RawServer string
	SNI       string
	Port      int
	Protocol  string
}

type regionBackendKey struct {
	RawServer string
	SNI       string
	Port      int
	Protocol  string
}

type regionObservation struct {
	region, source string
	checkedAt      time.Time
}

type pathRegion struct {
	region, source string
	checkedAt      time.Time
	conflict       bool
}

// groupedRegions carries one verdict per backend identity plus every node's own
// observation. A conflicted backend (observations disagree on the region) still
// writes each measured node's own verdict individually — what it skips is only
// sibling propagation, which has no honest value to spread.
type groupedRegions struct {
	byBackend map[regionBackendKey]pathRegion
	measured  map[uuid.UUID]regionObservation
}

// normalizeSNI canonicalizes a TLS server name for backend identity: DNS
// names are case-insensitive and feeds pad them inconsistently, so the raw
// string must not split one backend into two keys.
func normalizeSNI(sni string) string {
	return strings.ToLower(strings.TrimSpace(sni))
}

func groupRegionObservations(
	probes []regionProbeRow,
	regions, sources map[uuid.UUID]string,
	checkedAt map[uuid.UUID]time.Time,
) groupedRegions {
	out := groupedRegions{
		byBackend: make(map[regionBackendKey]pathRegion, len(probes)),
		measured:  make(map[uuid.UUID]regionObservation, len(probes)),
	}

	type candidate struct {
		region, source string
		checkedAt      time.Time
	}

	byBackendCands := make(map[regionBackendKey][]candidate, len(probes))
	for _, p := range probes {
		region := regions[p.ID]
		if p.RawServer == "" || region == "" {
			continue
		}
		source := sources[p.ID]
		if source == "" {
			source = "unknown"
		}
		when := checkedAt[p.ID]
		observation := regionObservation{
			region:    region,
			source:    source,
			checkedAt: when,
		}
		out.measured[p.ID] = observation

		key := regionBackendKey{
			RawServer: p.RawServer,
			SNI:       normalizeSNI(p.SNI),
			Port:      p.Port,
			Protocol:  p.Protocol,
		}
		byBackendCands[key] = append(byBackendCands[key], candidate{
			region:    region,
			source:    source,
			checkedAt: when,
		})
	}

	for backend, cands := range byBackendCands {
		// The verdict is the strongest-rank observation. The same region from a
		// weaker source is agreement, not conflict — the verdict keeps the
		// strongest evidence's source label (round 2 finding N1).
		winner := cands[0]
		conflict := false
		for _, c := range cands[1:] {
			if c.region != winner.region {
				conflict = true
				// Stronger rank wins; equal rank goes to the fresher
				// observation instead of candidate order.
				if regionSourceRank(c.source) > regionSourceRank(winner.source) ||
					(regionSourceRank(c.source) == regionSourceRank(winner.source) &&
						c.checkedAt.After(winner.checkedAt)) {
					winner = c
				}
				continue
			}

			winnerRank := regionSourceRank(winner.source)
			candidateRank := regionSourceRank(c.source)
			if candidateRank > winnerRank ||
				(candidateRank == winnerRank && c.checkedAt.After(winner.checkedAt)) {
				winner = c
			}
		}

		out.byBackend[backend] = pathRegion{
			region:    winner.region,
			source:    winner.source,
			checkedAt: winner.checkedAt,
			conflict:  conflict,
		}
	}

	return out
}

// regionSourceRank orders exit-region evidence by how directly it observes the
// exit. entry_colo outranks native_egress for the one case that matters: a
// Cloudflare Worker runs at the edge that accepted the connection and its
// sockets leave from that same edge, so the measured colo IS the exit, while
// GeoIP of the egress socket is guesswork (CF's 104.x pool is reported as US by
// every database regardless of colo). Verified 2026-11-26: node 1.162.164.53
// answered cf-ray …-TPE while native_egress had labelled it CA. entry_colo is
// only ever produced for CF- prefixed nodes, so nothing else is affected.
// legacy_egress resolves a country by script without keeping the IP;
// inbound_mmdb describes the entry and is the weakest claim of all.
func regionSourceRank(source string) int {
	switch source {
	case "entry_colo":
		return 4
	case "native_egress":
		return 3
	case "legacy_egress":
		return 1
	default:
		return 0
	}
}

// shouldReplaceRegion reports whether next may overwrite current. Evidence of
// equal or stronger rank always wins, so a node keeps improving; weaker evidence
// is refused. On 2026-11-22 one legacy_egress round (no egress IP) replaced
// three native_egress rounds and relabelled a Hong Kong exit as US.
func shouldReplaceRegion(current, next string) bool {
	return regionSourceRank(next) >= regionSourceRank(current)
}

type regionState struct {
	source    string
	checkedAt *time.Time
}

func regionStateRank(state regionState, sni string) int {
	rank := regionSourceRank(state.source)
	// This entry_colo value predates the Worker SNI gate and is stale
	// bookkeeping when the node does not name one of our Workers.
	if state.source == "entry_colo" && !naming.IsCFWorkerHost(sni) {
		return 0
	}
	return rank
}

// shouldWriteRegion applies the rank and freshness rules shared by measured
// nodes and propagated siblings. Equal-rank evidence may replace only when it
// is at least as recent as the stored measurement.
func shouldWriteRegion(current regionState, nextSource, sni string, nextAt time.Time) bool {
	currentRank := regionStateRank(current, sni)
	nextRank := regionSourceRank(nextSource)
	if currentRank > nextRank {
		return false
	}
	if currentRank == nextRank &&
		current.checkedAt != nil &&
		nextAt.Before(*current.checkedAt) {
		return false
	}
	return true
}

// regionWritePredicate is the SQL twin of shouldWriteRegion, appended to
// the region UPDATEs so the rank/freshness decision is re-evaluated
// against the row as it stands at write time (R11 B-4). The Go-side
// check reads a snapshot; ingestMu is per checker tag, so two tags
// writing the same node could both pass the snapshot check and the
// weaker/older observation, landing second, overwrote the stronger
// one. With the predicate in the UPDATE, the losing write matches zero
// rows — a concurrent win, not an error, and nothing retries it
// unconditionally.
//
// staleEntryColo mirrors regionStateRank: a stored entry_colo label on
// a node whose SNI names none of our Workers ranks zero. It is a Go-side
// fact about the node's SNI (one value per measured node, and per
// backend for siblings, which share the SNI by construction), bound as
// an integer so the comparison is valid on both dialects.
func regionWritePredicate(staleEntryColo bool, nextSource string, nextAt time.Time) (string, []any) {
	stale := 0
	if staleEntryColo {
		stale = 1
	}
	rank := `(CASE
		WHEN region_source = 'entry_colo' AND ? = 1 THEN 0
		WHEN region_source = 'entry_colo' THEN 4
		WHEN region_source = 'native_egress' THEN 3
		WHEN region_source = 'legacy_egress' THEN 1
		ELSE 0
	END)`
	nextRank := regionSourceRank(nextSource)
	predicate := ` AND ` + rank + ` <= ?
		AND (` + rank + ` < ? OR COALESCE(region_checked_at, ?) <= ?)`
	return predicate, []any{stale, nextRank, stale, nextRank, nextAt, nextAt}
}

// applyRegionUpdates writes the measured exit region for probed nodes and
// propagates it to siblings with the same backend identity: raw server, SNI,
// port and protocol. Nodes sharing only an entry address may reach different
// backends and must not inherit each other's exit region.
//
// Representative probing measures only a subset of nodes per round. Propagation
// keeps equivalent backend nodes current, while the rank and measurement-time
// checks prevent weaker or late results from replacing stronger, newer evidence.
// overrideCFRegionFromEntryColo replaces the region of self-built Cloudflare
// nodes with the country of the edge colo their entry IP actually lands on.
func (h *Handler) overrideCFRegionFromEntryColo(
	ctx context.Context,
	ids []uuid.UUID,
	regionUpdates, regionSources map[uuid.UUID]string,
) error {
	if len(ids) == 0 {
		return nil
	}

	type row struct {
		ID   uuid.UUID
		SNI  string
		Colo string
	}

	var rows []row
	// Separate statements keep each query below the bind-parameter limit.
	dialect := h.db.Dialector.Name()
	for _, chunk := range chunkUUIDs(ids, 5000) {
		var batch []row
		if err := h.db.WithContext(ctx).Raw(`
SELECT n.id,
       `+sniExpr("n.raw", dialect)+` AS sni,
       coalesce(e.colo,'') AS colo
FROM nodes n
LEFT JOIN entry_ips e ON e.ip = `+rawServerExpr("n.raw", "n.server", dialect)+`
WHERE n.id IN ?`, chunk).Scan(&batch).Error; err != nil {
			return err
		}
		rows = append(rows, batch...)
	}

	for _, r := range rows {
		// Gate on the SNI naming a Cloudflare-hosted Worker, not on the node's
		// name prefix.
		//
		// The substitution is valid when the request is terminated by a Worker:
		// the Worker runs at the edge that accepted the connection and its own
		// sockets leave from that same edge, so the measured entry colo IS the
		// exit. That holds even when the dial target is a third-party box — the
		// CF-TG* relays dial AWS/other hosts with servername=*.pages.dev and their
		// colo verdicts match their real exits (measured 2026-12-05: 262 such
		// nodes on entry_colo, spot-checked HKG→HK).
		//
		// It does NOT hold for a node whose SNI is an ordinary domain that merely
		// transits Cloudflare. Measured 2026-12-05: Altare-SG-NRT-XHTTP dials
		// 43.206.13.49 (AWS Tokyo, a preferred-entry IP swapped in for throughput)
		// and lands on colo NRT, so it was labelled JP — while its real egress
		// was 172.241.7.161 with cf-ray colo SIN. The old name-prefix test let it
		// through because a sibling on the same server, CF-TG3-NRT-07, has a CF-
		// name.
		if r.Colo == "" || !naming.IsCFWorkerHost(r.SNI) {
			continue
		}
		region := entryip.RegionForColo(r.Colo)
		if region == "" {
			continue
		}
		regionUpdates[r.ID] = region
		regionSources[r.ID] = "entry_colo"
	}

	return nil
}

// shouldPropagateToSiblings reports whether a region observation may be written
// to one node sharing the backend identity, given whether that node itself
// dials a Cloudflare-hosted Worker.
//
// entry_colo is the one source that must not be inherited freely. It is measured
// where a Cloudflare Worker terminated the request, and only there does the edge
// equal the exit; a sibling whose SNI is an ordinary domain forwards on and
// leaves from somewhere else entirely.
//
// Measured 2026-12-05: Altare-SG-NRT-XHTTP shares 43.206.13.49 with CF-TG3-NRT-07,
// inherited its JP verdict, and showed JP in the subscription while its real
// egress was 172.241.7.161 with cf-ray colo SIN.
func shouldPropagateToSiblings(source string, siblingDialsWorker bool) bool {
	if source != "entry_colo" {
		return true
	}
	return siblingDialsWorker
}

// siblingSNI is one unarchived node on a shared raw dial target, with the
// hostname it presents in the TLS handshake and the evidence label and
// measurement time its region currently carries.
type siblingSNI struct {
	ID              uuid.UUID  `gorm:"column:id"`
	SNI             string     `gorm:"column:sni"`
	Port            int        `gorm:"column:port"`
	Protocol        string     `gorm:"column:protocol"`
	RegionSource    string     `gorm:"column:region_source"`
	RegionCheckedAt *time.Time `gorm:"column:region_checked_at"`
}

// siblingsForWrite keeps siblings that match the complete backend identity and
// may receive a region write of the given source. Three gates apply per
// sibling:
//
//   - the SNI, port and protocol must match the measured backend,
//   - shouldPropagateToSiblings keeps entry_colo behind the Worker SNI gate,
//   - the stored evidence rank and measurement time must allow the write.
//
// A stored entry_colo on a sibling whose SNI names none of our Workers predates
// the tightened gate and ranks zero, so a native measurement can correct it
// (round 3 finding C1') instead of the stale label blocking every correction.
//
// Both predicates live in Go on purpose: restating the Worker test in SQL
// would let it drift from naming.IsCFWorkerHost.
func siblingsForWrite(
	source string,
	target regionBackendKey,
	winnerCheckedAt time.Time,
	rows []siblingSNI,
) []uuid.UUID {
	keep := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		if normalizeSNI(r.SNI) != target.SNI ||
			r.Port != target.Port ||
			r.Protocol != target.Protocol {
			continue
		}
		if !shouldPropagateToSiblings(source, naming.IsCFWorkerHost(r.SNI)) {
			continue
		}

		current := regionState{
			source:    r.RegionSource,
			checkedAt: r.RegionCheckedAt,
		}
		if !shouldWriteRegion(current, source, r.SNI, winnerCheckedAt) {
			continue
		}
		keep = append(keep, r.ID)
	}
	return keep
}

// siblingSNIs lists every unarchived node dialling rawServer with its backend
// identity and the evidence label and measurement time its region currently
// carries.
//
// No alive guard, for the same reason as the UPDATE that consumes the list:
// this runs after the alive decision, and gating again would only drop the
// region of a node this same round just revived. The predicate stays in
// naming.IsCFWorkerHost rather than being restated in SQL, so the two cannot
// drift apart.
func (h *Handler) siblingSNIs(ctx context.Context, rawServer string) ([]siblingSNI, error) {
	var rows []siblingSNI
	err := h.db.WithContext(ctx).Model(&model.Node{}).
		Select(`id,
		        `+sniExpr("raw", h.db.Dialector.Name())+` AS sni,
		        port,
		        protocol,
		        COALESCE(region_source, '') AS region_source,
		        region_checked_at`).
		Where("archived_at IS NULL AND "+rawServerExpr("raw", "server", h.db.Dialector.Name())+" = ?", rawServer).
		Scan(&rows).Error
	return rows, err
}

func (h *Handler) loadCurrentRegionState(
	ctx context.Context,
	ids []uuid.UUID,
) (map[uuid.UUID]regionState, error) {
	out := make(map[uuid.UUID]regionState, len(ids))

	type row struct {
		ID        uuid.UUID  `gorm:"column:id"`
		Source    string     `gorm:"column:source"`
		CheckedAt *time.Time `gorm:"column:checked_at"`
	}

	var rows []row
	for _, chunk := range chunkUUIDs(ids, 5000) {
		var batch []row
		if err := h.db.WithContext(ctx).Model(&model.Node{}).
			// COALESCE like siblingSNIs: legacy rows can carry NULL
			// region_source (AutoMigrate never tightened the column),
			// and scanning NULL into string aborted the whole batch
			// before any region was written (R11 B-3).
			Select("id, COALESCE(region_source, '') AS source, region_checked_at AS checked_at").
			Where("id IN ?", chunk).Scan(&batch).Error; err != nil {
			return nil, err
		}
		rows = append(rows, batch...)
	}

	for _, r := range rows {
		out[r.ID] = regionState{
			source:    r.Source,
			checkedAt: r.CheckedAt,
		}
	}
	return out, nil
}

func (h *Handler) applyRegionUpdates(
	ctx context.Context,
	regionUpdates map[uuid.UUID]string,
	regionSources map[uuid.UUID]string,
	checkedAt map[uuid.UUID]time.Time,
	defaultTime time.Time,
	identities map[uuid.UUID]RegionIdentity,
) error {
	if len(regionUpdates) == 0 {
		return nil
	}

	ids := make([]uuid.UUID, 0, len(regionUpdates))
	for id := range regionUpdates {
		ids = append(ids, id)
	}

	// The backend identity rides along because evidence-strength corrections
	// need it: an entry_colo label on a node whose SNI names none of our Workers
	// predates the tightened gate and must not block a native correction.
	var probes []regionProbeRow
	dialect := h.db.Dialector.Name()
	for _, chunk := range chunkUUIDs(ids, 5000) {
		var batch []regionProbeRow
		if err := h.db.WithContext(ctx).Model(&model.Node{}).
			Select(`id,
		        `+rawServerExpr("raw", "server", dialect)+` AS raw_server,
		        `+sniExpr("raw", dialect)+` AS sni,
		        port,
		        protocol`).
			Where("id IN ?", chunk).Scan(&batch).Error; err != nil {
			return err
		}
		probes = append(probes, batch...)
	}

	evidenceTimes := make(map[uuid.UUID]time.Time, len(regionUpdates))
	for id := range regionUpdates {
		when, ok := checkedAt[id]
		if !ok || when.IsZero() {
			when = defaultTime
		}
		evidenceTimes[id] = when
	}

	currentStates, err := h.loadCurrentRegionState(ctx, ids)
	if err != nil {
		return err
	}

	// Drop updates that would weaken the evidence already on the row. Equal
	// rank is decided by measurement time, so a late result cannot replace a
	// newer observation. A stored entry_colo on a non-Worker SNI is stale
	// bookkeeping from before the tightened gate (round 2 finding N4): its rank
	// is zero, so a native measurement corrects it instead of being refused.
	sniByID := make(map[uuid.UUID]string, len(probes))
	probeByID := make(map[uuid.UUID]regionProbeRow, len(probes))
	for _, p := range probes {
		sniByID[p.ID] = p.SNI
		probeByID[p.ID] = p
	}

	// Drop every update whose captured backend identity (dispatch snapshot,
	// or submission-time fallback) no longer matches the row (R15/A-11). Legacy
	// payloads carry no identities and keep the old behavior.
	for id := range regionUpdates {
		identity, captured := identities[id]
		if !captured {
			continue
		}
		probe := probeByID[id]
		if probe.ID == uuid.Nil ||
			identity.RawServer != probe.RawServer ||
			normalizeSNI(identity.SNI) != normalizeSNI(probe.SNI) ||
			identity.Port != probe.Port || identity.Protocol != probe.Protocol {
			delete(regionUpdates, id)
			delete(regionSources, id)
			delete(evidenceTimes, id)
		}
	}

	for id, next := range regionSources {
		current, ok := currentStates[id]
		if !ok {
			continue
		}
		if !shouldWriteRegion(current, next, sniByID[id], evidenceTimes[id]) {
			delete(regionUpdates, id)
			delete(regionSources, id)
			delete(evidenceTimes, id)
		}
	}

	grouped := groupRegionObservations(
		probes,
		regionUpdates,
		regionSources,
		evidenceTimes,
	)

	// 1. Every measured node gets its own verdict, conflicted groups included.
	//    Skipping the write here is what kept revived nodes region-less (round 2
	//    finding N1): the node's own observation outranks whatever the group
	//    disagreed about.
	rejected := make(map[uuid.UUID]struct{})
	evidenceRefreshed := false
	for id, observation := range grouped.measured {
		next, has := regionUpdates[id]
		if !has {
			continue
		}

		// The source label comes from the normalized observation ("unknown"
		// when the round carried none), never from the raw map, so a conflicted
		// group cannot write an empty region_source (round 3 finding C2').
		predicate, predicateArgs := regionWritePredicate(
			!naming.IsCFWorkerHost(sniByID[id]),
			observation.source,
			observation.checkedAt,
		)
		identityPredicate := ""
		var identityArgs []any
		identity, captured := identities[id]
		if captured {
			identityPredicate = `
			  AND ` + rawServerExpr("raw", "server", dialect) + ` = ?
			  AND port = ?
			  AND protocol = ?
			  AND lower(trim(` + sniExpr("raw", dialect) + `)) = ?`
			identityArgs = []any{
				identity.RawServer,
				identity.Port,
				identity.Protocol,
				normalizeSNI(identity.SNI),
			}
		}
		args := []any{
			next,
			observation.source,
			observation.checkedAt,
			time.Now().UTC(),
			id,
		}
		args = append(args, identityArgs...)
		args = append(args,
			next,
			observation.source,
			observation.checkedAt,
		)
		args = append(args, predicateArgs...)
		result := h.db.WithContext(ctx).Exec(`
			UPDATE nodes
			SET region = ?, region_source = ?, region_checked_at = ?, updated_at = ?
			WHERE id = ?
			  `+identityPredicate+`
			  AND (
				region IS DISTINCT FROM ?
				OR region_source IS DISTINCT FROM ?
				OR region_checked_at IS DISTINCT FROM ?
			  )`+predicate,
			args...,
		)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			// R15/A-10: a predicate-rejected observation must not spread to
			// siblings. The identical-triple IS DISTINCT no-op already
			// carries this evidence and stays valid group evidence; a row
			// holding a different region that blocked the write (or a
			// vanished row) removes the observation from propagation.
			var current struct {
				RawServer string     `gorm:"column:raw_server"`
				SNI       string     `gorm:"column:sni"`
				Port      int        `gorm:"column:port"`
				Protocol  string     `gorm:"column:protocol"`
				Region    string     `gorm:"column:region"`
				Source    string     `gorm:"column:region_source"`
				CheckedAt *time.Time `gorm:"column:region_checked_at"`
			}
			read := h.db.WithContext(ctx).Model(&model.Node{}).
				Select("COALESCE("+rawServerExpr("raw", "server", dialect)+", '') AS raw_server, "+
					"COALESCE("+sniExpr("raw", dialect)+", '') AS sni, port, protocol, "+
					"COALESCE(region, '') AS region, COALESCE(region_source, '') AS region_source, region_checked_at").
				Where("id = ?", id).Take(&current)
			if read.Error != nil && !errors.Is(read.Error, gorm.ErrRecordNotFound) {
				return read.Error
			}
			if captured &&
				(current.RawServer != identity.RawServer ||
					current.Port != identity.Port ||
					current.Protocol != identity.Protocol ||
					normalizeSNI(current.SNI) != normalizeSNI(identity.SNI)) {
				rejected[id] = struct{}{}
			}
			switch {
			case errors.Is(read.Error, gorm.ErrRecordNotFound):
				rejected[id] = struct{}{}
			case current.Region == next && current.Source == observation.source &&
				current.CheckedAt != nil && current.CheckedAt.Equal(observation.checkedAt):
				// Identical triple: distinct-guard no-op, not a rejection.
			case current.Region == next && current.CheckedAt != nil &&
				current.CheckedAt.After(observation.checkedAt):
				// Same region, newer stored evidence: propagation should
				// carry the stored freshness, not this older reading.
				if current.Source != "" {
					regionSources[id] = current.Source
				}
				evidenceTimes[id] = *current.CheckedAt
				evidenceRefreshed = true
			case current.Region != next:
				rejected[id] = struct{}{}
			}
		}
	}

	if evidenceRefreshed && len(rejected) == 0 {
		grouped = groupRegionObservations(probes, regionUpdates, regionSources, evidenceTimes)
	}
	if len(rejected) > 0 {
		for id := range rejected {
			delete(regionUpdates, id)
			delete(regionSources, id)
			delete(evidenceTimes, id)
		}
		// Recompute winner and conflict without the losing observations so
		// a rejected measured write cannot influence propagation (R15/A-10).
		grouped = groupRegionObservations(probes, regionUpdates, regionSources, evidenceTimes)
	}

	// 2. Sibling propagation runs only for backend groups whose observations
	//    AGREE on the region. Conflicted groups have no honest verdict to spread:
	//    their measured nodes were written individually above.
	for backend, value := range grouped.byBackend {
		if value.conflict || value.region == "" {
			continue
		}

		// Per-sibling eligibility is computed in Go for EVERY write: the
		// entry_colo sibling gate, complete backend identity check and the
		// evidence rank and freshness guards all need the sibling's own state.
		siblings, err := h.siblingSNIs(ctx, backend.RawServer)
		if err != nil {
			return err
		}

		keep := siblingsForWrite(
			value.source,
			backend,
			value.checkedAt,
			siblings,
		)
		if len(keep) == 0 {
			continue
		}

		// Siblings share the backend SNI by construction, so one
		// stale-entry_colo flag covers the whole batch. The predicate
		// re-checks rank/freshness at write time (R11 B-4), and keep
		// is chunked like every other batch in this file so a large
		// backend cannot exceed the bind-parameter limit (R11 B-5).
		predicate, predicateArgs := regionWritePredicate(
			!naming.IsCFWorkerHost(backend.SNI),
			value.source,
			value.checkedAt,
		)
		for _, chunk := range chunkUUIDs(keep, 5000) {
			// Re-verify the full backend identity at write time so a
			// concurrent edit cannot let this sibling batch overwrite
			// nodes that no longer share the backend (R14/A3-3).
			query := `
			UPDATE nodes
			SET region = ?, region_source = ?, region_checked_at = ?, updated_at = ?
			WHERE archived_at IS NULL
			  AND ` + rawServerExpr("raw", "server", dialect) + ` = ?
			  AND port = ?
			  AND protocol = ?
			  AND lower(trim(` + sniExpr("raw", dialect) + `)) = ?
			  AND id IN (` + strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",") + `)
			  AND (
				region IS DISTINCT FROM ?
				OR region_source IS DISTINCT FROM ?
				OR region_checked_at IS DISTINCT FROM ?
			  )` + predicate

			args := []any{
				value.region,
				value.source,
				value.checkedAt,
				time.Now().UTC(),
				backend.RawServer,
				backend.Port,
				backend.Protocol,
				backend.SNI,
			}
			for _, id := range chunk {
				args = append(args, id)
			}
			args = append(
				args,
				value.region,
				value.source,
				value.checkedAt,
			)
			args = append(args, predicateArgs...)

			if err := h.db.WithContext(ctx).Exec(query, args...).Error; err != nil {
				return err
			}
		}
	}

	return nil
}

// normalizeRegionValue accepts two-letter region codes (including
// UN) and recognized alpha-3 codes, upper-cased and trimmed. Anything else
// returns "" so the value is dropped instead of reaching exact-match region
// logic ("cn" bypassing the CN exclusion, " HK " splitting quota blocks —
// B2-S4/B3-S6).
// F1-21: map alpha-3 through the shared normalizer so checker and GeoIP
// evidence cannot silently bypass the AI gate or region quotas.
func normalizeRegionValue(s string) string {
	return filter.NormalizeRegion(s)
}

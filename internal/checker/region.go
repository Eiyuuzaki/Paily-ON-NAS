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
	"strings"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/entryip"
	"github.com/Eiyuuzaki/paily-on-nas/internal/naming"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
)

type regionProbeRow struct {
	ID        uuid.UUID
	RawServer string
}

type pathRegion struct {
	region, source string
	conflict       bool
}

func groupRegionObservations(probes []regionProbeRow, regions, sources map[uuid.UUID]string) map[string]pathRegion {
	grouped := make(map[string]pathRegion, len(probes))
	for _, p := range probes {
		region := regions[p.ID]
		if p.RawServer == "" || region == "" {
			continue
		}
		source := sources[p.ID]
		if source == "" {
			source = "unknown"
		}
		previous, ok := grouped[p.RawServer]
		if !ok {
			grouped[p.RawServer] = pathRegion{region: region, source: source}
			continue
		}
		if previous.region != region || previous.source != source {
			previous.conflict = true
			grouped[p.RawServer] = previous
		}
	}
	return grouped
}

// regionSourceRank orders exit-region evidence by how directly it observes the
// exit. entry_colo outranks native_egress for the one case that matters: a
// Cloudflare Worker runs at the edge that accepted the connection and its
// sockets leave from that same edge, so the measured colo IS the exit, while
// GeoIP of the egress socket is guesswork (CF's 104.x pool is reported as US by
// every database regardless of colo). Verified 2026-11-26: node 1.162.164.53
// answered cf-ray …-TPE while native_egress had labelled it CA. entry_colo is
// only ever produced for CF- prefixed nodes, so nothing else is affected.
// legacy_egress resolves a country by script without keeping the IP; inbound_mmdb
// describes the entry and is the weakest claim of all.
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
// is refused. On 2026-11-22 one legacy_egress round (no egress IP) replaced three
// native_egress rounds and relabelled a Hong Kong exit as US.
func shouldReplaceRegion(current, next string) bool {
	return regionSourceRank(next) >= regionSourceRank(current)
}

// applyRegionUpdates writes the measured exit region for probed nodes and
// propagates it to every alive sibling on the same server. All nodes on one
// server dial the same entry IP and the same Worker, so their exit behavior
// is identical — but under representative probing only ~2 nodes per server
// are measured per round, and without propagation the other siblings keep a
// stale region for days (2026-11-15: subscription showed US for nodes whose
// daytime exit was HK, because their last probe was a night round).
// overrideCFRegionFromEntryColo replaces the region of self-built Cloudflare
// nodes with the country of the edge colo their entry IP actually lands on.
func (h *Handler) overrideCFRegionFromEntryColo(ctx context.Context, ids []uuid.UUID, regionUpdates, regionSources map[uuid.UUID]string) {
	if len(ids) == 0 {
		return
	}
	type row struct {
		ID   uuid.UUID
		SNI  string
		Colo string
	}
	var rows []row
	if err := h.db.WithContext(ctx).Raw(`
SELECT n.id,
       coalesce(n.raw::jsonb->>'servername', n.raw::jsonb->>'sni', '') AS sni,
       coalesce(e.colo,'') AS colo
FROM nodes n
LEFT JOIN entry_ips e ON e.ip = n.server
WHERE n.id IN ?`, ids).Scan(&rows).Error; err != nil {
		return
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
		// and lands on colo NRT, so it was labelled JP — while its real egress was
		// 172.241.7.161 with cf-ray colo SIN. The old name-prefix test let it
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
}

// shouldPropagateToSiblings reports whether a region observation may be written
// to one node sharing the raw dial target, given whether that node itself dials
// a Cloudflare-hosted Worker.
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
// hostname it presents in the TLS handshake.
type siblingSNI struct {
	ID  uuid.UUID `gorm:"column:id"`
	SNI string    `gorm:"column:sni"`
}

// siblingsEligible keeps the siblings that may inherit a region observed on
// their raw server. Only entry_colo is conditional, and it is conditional per
// sibling: the verdict describes the exit of a node only when that node itself
// dials a Cloudflare-hosted Worker. Every other source is exit-measured and
// reaches the whole server.
func siblingsEligible(source string, rows []siblingSNI) []uuid.UUID {
	keep := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		if shouldPropagateToSiblings(source, naming.IsCFWorkerHost(r.SNI)) {
			keep = append(keep, r.ID)
		}
	}
	return keep
}

// siblingSNIs lists every unarchived node dialling rawServer with its SNI.
//
// No alive guard, for the same reason as the UPDATE that consumes the list:
// this runs after the alive decision, and gating again would only drop the
// region of a node this same round just revived. The predicate stays in
// naming.IsCFWorkerHost rather than being restated in SQL, so the two cannot
// drift apart.
func (h *Handler) siblingSNIs(ctx context.Context, rawServer string) ([]siblingSNI, error) {
	var rows []siblingSNI
	err := h.db.WithContext(ctx).Model(&model.Node{}).
		Select("id, COALESCE(raw::jsonb->>'servername', raw::jsonb->>'sni', '') AS sni").
		Where("archived_at IS NULL AND COALESCE(raw::jsonb->>'server', server) = ?", rawServer).
		Scan(&rows).Error
	return rows, err
}

// unsupportedAIRegions are countries OpenAI does not serve. Reaching chatgpt.com
// from one of them is not "access", so the capability flag is cleared.
var unsupportedAIRegions = []string{"CN", "HK", "MO", "RU", "IR", "KP", "CU", "SY"}

// gateAICapabilities clears access-chatgpt for nodes whose measured exit region
// is not served by OpenAI. Runs after region updates so it sees the final value.
func (h *Handler) gateAICapabilities(ctx context.Context) {
	// NOTE: GORM Exec does NOT expand a []string into an IN list the way Where
	// does; "= ANY(?)" reached Postgres as ANY('CN','HK') and failed with
	// "syntax error at or near ","" on every checker round (2026-11-21), so the
	// gate never ran and nodes in OpenAI-blocked regions kept a stale
	// access-chatgpt=true. Build the placeholder list explicitly instead.
	if len(unsupportedAIRegions) == 0 {
		return
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(unsupportedAIRegions)), ",")
	args := make([]any, 0, len(unsupportedAIRegions))
	for _, region := range unsupportedAIRegions {
		args = append(args, region)
	}
	query := `
UPDATE node_deep_checks d
SET streaming_result = (d.streaming_result::jsonb || '{"access-chatgpt": false}'::jsonb)::text
WHERE d.checked_at > now() - interval '3 days'
  AND d.streaming_result::jsonb->>'access-chatgpt' = 'true'
  AND d.node_id IN (SELECT id FROM nodes WHERE region IN (` + placeholders + `))`
	if err := h.db.WithContext(ctx).Exec(query, args...).Error; err != nil {
		log.Warn().Err(err).Msg("checker: ai capability gate failed")
	}
}

// loadCurrentRegionSources reads the region_source already stored for each node,
// so applyRegionUpdates can refuse evidence weaker than what it already holds.
func (h *Handler) loadCurrentRegionSources(ctx context.Context, ids []uuid.UUID) map[uuid.UUID]string {
	out := make(map[uuid.UUID]string, len(ids))
	if len(ids) == 0 {
		return out
	}
	type row struct {
		ID     uuid.UUID
		Source string
	}
	var rows []row
	if err := h.db.WithContext(ctx).Model(&model.Node{}).
		Select("id, region_source AS source").
		Where("id IN ?", ids).Scan(&rows).Error; err != nil {
		log.Warn().Err(err).Msg("checker: region source lookup failed; applying updates unguarded")
		return out
	}
	for _, r := range rows {
		out[r.ID] = r.Source
	}
	return out
}

func (h *Handler) applyRegionUpdates(ctx context.Context, regionUpdates map[uuid.UUID]string, regionSources map[uuid.UUID]string) {
	if len(regionUpdates) == 0 {
		return
	}
	// Propagate: join each measured (node -> region) to all alive nodes whose
	// RAW dial target (raw.server) matches the measured node's raw server.
	// The server COLUMN is a rotation label that may diverge from the raw
	// dial target (2026-11-15: 1053 nodes with column != raw.server) — the
	// checker dials raw, so exit geo follows raw, and grouping by column
	// painted JP-named nodes with US verdicts from unrelated US-v6 nodes.
	ids := make([]uuid.UUID, 0, len(regionUpdates))
	for id := range regionUpdates {
		ids = append(ids, id)
	}
	var probes []regionProbeRow
	if err := h.db.WithContext(ctx).Model(&model.Node{}).
		Select("id, COALESCE(raw::jsonb->>'server', server) AS raw_server").
		Where("id IN ?", ids).Scan(&probes).Error; err != nil {
		log.Warn().Err(err).Int("nodes", len(ids)).Msg("checker: region probe lookup failed")
		return
	}
	// Drop updates that would weaken the evidence already on the row.
	currentSources := h.loadCurrentRegionSources(ctx, ids)
	for id, next := range regionSources {
		if current, ok := currentSources[id]; ok && !shouldReplaceRegion(current, next) {
			delete(regionUpdates, id)
			delete(regionSources, id)
		}
	}
	if len(regionUpdates) == 0 {
		return
	}
	byRawServer := groupRegionObservations(probes, regionUpdates, regionSources)
	for rawServer, value := range byRawServer {
		if value.conflict {
			log.Warn().Str("raw_server", rawServer).Msg("checker: conflicting region observations; skip sibling propagation")
			continue
		}
		// No alive = true guard here: this now runs after the alive decision, so
		// every node in the round already carries its verdict, and gating again
		// would only drop the region of a node this same round just revived.
		//
		// entry_colo must not be inherited by a sibling that does not itself dial a
		// Cloudflare-hosted Worker. The colo was measured where a Worker terminated
		// the request, and only there does edge == exit; a sibling whose SNI is an
		// ordinary domain forwards on and exits elsewhere (2026-12-05:
		// Altare-SG-NRT-XHTTP inherited JP from CF-TG3-NRT-07 while its real egress
		// was 172.241.7.161 / colo SIN). Such a sibling keeps whatever
		// native_egress measured for it.
		// The gate is per sibling, not per server: the UPDATE below is limited to
		// the siblings that pass shouldPropagateToSiblings for their OWN SNI.
		// Asking once per server ("does any sibling dial a Worker?") passed the
		// plain-domain sibling through whenever it shared the IP with a Worker
		// node, which is exactly the 2026-12-05 layout above.
		query := `
			UPDATE nodes SET region = ?, region_source = ?, updated_at = NOW()
			WHERE archived_at IS NULL
			  AND COALESCE(raw::jsonb->>'server', server) = ?`
		args := []any{value.region, value.source, rawServer}
		if value.source == "entry_colo" {
			siblings, err := h.siblingSNIs(ctx, rawServer)
			if err != nil {
				log.Warn().Err(err).Str("raw_server", rawServer).Msg("checker: sibling SNI lookup failed; entry_colo not propagated")
				continue
			}
			keep := siblingsEligible(value.source, siblings)
			if len(keep) == 0 {
				continue
			}
			// GORM's Exec does not expand a slice into an IN list; build the
			// placeholders explicitly (the trap gateAICapabilities documents).
			query += ` AND id IN (` + strings.TrimSuffix(strings.Repeat("?,", len(keep)), ",") + `)`
			for _, id := range keep {
				args = append(args, id)
			}
		}
		query += `
			  AND (region IS DISTINCT FROM ? OR region_source IS DISTINCT FROM ?)`
		args = append(args, value.region, value.source)
		if err := h.db.WithContext(ctx).Exec(query, args...).Error; err != nil {
			log.Warn().Err(err).Str("raw_server", rawServer).Msg("checker: region sibling update failed")
		}
	}
}

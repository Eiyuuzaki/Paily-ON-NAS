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
)

type regionProbeRow struct {
	ID        uuid.UUID
	RawServer string
}

type regionObservation struct {
	region, source string
}

type pathRegion struct {
	region, source string
	conflict       bool
}

// groupedRegions carries one verdict per raw server plus every node's own
// observation. A conflicted group (observations disagree on the region) still
// writes each measured node's own verdict individually — what it skips is only
// the sibling propagation, which has no honest value to spread.
type groupedRegions struct {
	byServer map[string]pathRegion
	measured map[uuid.UUID]regionObservation
}

func groupRegionObservations(probes []regionProbeRow, regions, sources map[uuid.UUID]string) groupedRegions {
	out := groupedRegions{
		byServer: make(map[string]pathRegion, len(probes)),
		measured: make(map[uuid.UUID]regionObservation, len(probes)),
	}
	type candidate struct {
		region, source string
	}
	byServerCands := make(map[string][]candidate, len(probes))
	for _, p := range probes {
		region := regions[p.ID]
		if p.RawServer == "" || region == "" {
			continue
		}
		source := sources[p.ID]
		if source == "" {
			source = "unknown"
		}
		out.measured[p.ID] = regionObservation{region: region, source: source}
		byServerCands[p.RawServer] = append(byServerCands[p.RawServer], candidate{region: region, source: source})
	}
	for server, cands := range byServerCands {
		// The verdict is the strongest-rank observation. The same region from a
		// weaker source is agreement, not conflict — the verdict keeps the
		// strongest evidence's source label (round 2 finding N1).
		winner := cands[0]
		conflict := false
		for _, c := range cands[1:] {
			if c.region != winner.region {
				conflict = true
				if regionSourceRank(c.source) > regionSourceRank(winner.source) {
					winner = c
				}
				continue
			}
			if regionSourceRank(c.source) > regionSourceRank(winner.source) {
				winner.source = c.source
			}
		}
		out.byServer[server] = pathRegion{region: winner.region, source: winner.source, conflict: conflict}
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
func (h *Handler) overrideCFRegionFromEntryColo(ctx context.Context, ids []uuid.UUID, regionUpdates, regionSources map[uuid.UUID]string) error {
	if len(ids) == 0 {
		return nil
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
LEFT JOIN entry_ips e ON e.ip = COALESCE(n.raw::jsonb->>'server', n.server)
WHERE n.id IN ?`, ids).Scan(&rows).Error; err != nil {
		return err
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
	return nil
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
func (h *Handler) gateAICapabilities(ctx context.Context) error {
	// NOTE: GORM Exec does NOT expand a []string into an IN list the way Where
	// does; "= ANY(?)" reached Postgres as ANY('CN','HK') and failed with
	// "syntax error at or near ","" on every checker round (2026-11-21), so the
	// gate never ran and nodes in OpenAI-blocked regions kept a stale
	// access-chatgpt=true. Build the placeholder list explicitly instead.
	if len(unsupportedAIRegions) == 0 {
		return nil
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
	return h.db.WithContext(ctx).Exec(query, args...).Error
}

// loadCurrentRegionSources reads the region_source already stored for each node,
// so applyRegionUpdates can refuse evidence weaker than what it already holds.
func (h *Handler) loadCurrentRegionSources(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	out := make(map[uuid.UUID]string, len(ids))
	type row struct {
		ID     uuid.UUID
		Source string
	}
	var rows []row
	if err := h.db.WithContext(ctx).Model(&model.Node{}).
		Select("id, region_source AS source").
		Where("id IN ?", ids).Scan(&rows).Error; err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.ID] = r.Source
	}
	return out, nil
}

func (h *Handler) applyRegionUpdates(ctx context.Context, regionUpdates map[uuid.UUID]string, regionSources map[uuid.UUID]string) error {
	if len(regionUpdates) == 0 {
		return nil
	}
	ids := make([]uuid.UUID, 0, len(regionUpdates))
	for id := range regionUpdates {
		ids = append(ids, id)
	}
	// The SNI rides along because evidence-strength corrections need it: an
	// entry_colo label on a node whose SNI names none of our Workers predates
	// the tightened gate and must not block a native correction.
	var probes []struct {
		ID        uuid.UUID
		RawServer string
		SNI       string
	}
	if err := h.db.WithContext(ctx).Model(&model.Node{}).
		Select(`id, COALESCE(raw::jsonb->>'server', server) AS raw_server,
		        coalesce(nullif(raw::jsonb->>'servername',''), nullif(raw::jsonb->>'sni',''), '') AS sni`).
		Where("id IN ?", ids).Scan(&probes).Error; err != nil {
		return err
	}
	// Drop updates that would weaken the evidence already on the row. A stored
	// entry_colo on a non-Worker SNI is stale bookkeeping from before the
	// tightened gate (round 2 finding N4): its rank is zero, so a native
	// measurement corrects it instead of being refused.
	sniByID := make(map[uuid.UUID]string, len(probes))
	for _, p := range probes {
		sniByID[p.ID] = p.SNI
	}
	currentSources, err := h.loadCurrentRegionSources(ctx, ids)
	if err != nil {
		return err
	}
	for id, next := range regionSources {
		current, ok := currentSources[id]
		if !ok {
			continue
		}
		currentRank := regionSourceRank(current)
		if current == "entry_colo" && !naming.IsCFWorkerHost(sniByID[id]) {
			currentRank = 0
		}
		if currentRank > regionSourceRank(next) {
			delete(regionUpdates, id)
			delete(regionSources, id)
		}
	}
	grouped := groupRegionObservations(probesAsRows(probes), regionUpdates, regionSources)

	// 1. Every measured node gets its own verdict, conflicted groups included.
	//    Skipping the write here is what kept revived nodes region-less (round 2
	//    finding N1): the node's own observation outranks whatever the group
	//    disagreed about.
	for id := range grouped.measured {
		next, has := regionUpdates[id]
		if !has {
			continue // refused by the evidence-rank pre-filter above
		}
		// The source label comes from the normalized observation ("unknown"
		// when the round carried none), never from the raw map, so a conflicted
		// group cannot write an empty region_source (round 3 finding C2').
		source := grouped.measured[id].source
		if err := h.db.WithContext(ctx).Exec(`
			UPDATE nodes SET region = ?, region_source = ?, updated_at = NOW()
			WHERE id = ? AND (region IS DISTINCT FROM ? OR region_source IS DISTINCT FROM ?)`,
			next, source, id, next, source).Error; err != nil {
			return err
		}
	}

	// 2. Sibling propagation runs only for groups whose observations AGREE on
	//    the region. Conflicted groups have no honest verdict to spread: their
	//    measured nodes were written individually above.
	for rawServer, value := range grouped.byServer {
		if value.conflict || value.region == "" {
			continue
		}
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
		//
		// The evidence-rank condition (round 2 finding N2) stops a weaker
		// observation from downgrading a sibling that already holds stronger
		// evidence — native_egress must not erase a Worker sibling's entry_colo.
		query := `
			UPDATE nodes SET region = ?, region_source = ?, updated_at = NOW()
			WHERE archived_at IS NULL
			  AND COALESCE(raw::jsonb->>'server', server) = ?
			  AND CASE region_source WHEN 'entry_colo' THEN 4 WHEN 'native_egress' THEN 3
			      WHEN 'legacy_egress' THEN 1 ELSE 0 END <= ?`
		args := []any{value.region, value.source, rawServer, regionSourceRank(value.source)}
		if value.source == "entry_colo" {
			siblings, err := h.siblingSNIs(ctx, rawServer)
			if err != nil {
				return err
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
			return err
		}
	}
	return nil
}

// probesAsRows adapts the enriched probe rows to the shape the observation
// grouping expects.
func probesAsRows(probes []struct {
	ID        uuid.UUID
	RawServer string
	SNI       string
}) []regionProbeRow {
	rows := make([]regionProbeRow, 0, len(probes))
	for _, p := range probes {
		rows = append(rows, regionProbeRow{ID: p.ID, RawServer: p.RawServer})
	}
	return rows
}

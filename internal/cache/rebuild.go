package cache

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cfhealth"
	"github.com/Eiyuuzaki/paily-on-nas/internal/cfhost"
	"github.com/Eiyuuzaki/paily-on-nas/internal/cfquota"
	"github.com/Eiyuuzaki/paily-on-nas/internal/config"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtime"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/settings"
	"github.com/Eiyuuzaki/paily-on-nas/internal/filter"
	sponsorPkg "github.com/Eiyuuzaki/paily-on-nas/internal/sponsor"
	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
)

// defaultMaxStaleHours is how old a node's own last DIRECT check may be before
// it stops being distributed. 12h is three times the alive-check window
// (node_alive_check_window_minutes default 240m), so a node that the rotation
// simply has not reached yet is never confused with one that stopped working.
const defaultMaxStaleHours = 12

// PathVerdictMaxAge bounds how long a data-path verdict (and, by the same
// cadence argument, a streaming/unlock result) may describe a node. Deep
// rounds refresh both, so a verdict older than a week means the probe
// stopped writing it — a stale path_ok=false must not ban a node forever,
// and a stale path_ok=true/unlock must not vouch for it forever either
// (reaudit5 M4). Expired evidence reads as "never probed", the same
// absence-of-evidence state distribution already keeps.
const PathVerdictMaxAge = 7 * 24 * time.Hour

// Rebuild reads alive nodes from db, partitions them by checker tag, and
// atomically replaces the per-tag and global sub-caches inside c.
//
// 4-phase approach:
//
//	A – bulk DB queries (nodes, latest runs, alive rows, tag scores, deep rows, sources)
//	B – build per-tag sub-caches (only nodes alive in that tag's latest run)
//	C – build global sub-cache (union, score = nodes.score AVG across tags)
//	D – atomic swap
func Rebuild(ctx context.Context, db *gorm.DB, cfg *config.Config, c *AliveCache) error {
	// Pin every read below to one DB generation. Without a snapshot a
	// checker round / archive / account-disable landing mid-rebuild could
	// publish a combination (old alive set + new scores, disabled account's
	// nodes + new exhausted set) that never coexisted in the database
	// (reaudit5 M2). Repeatable-read on PostgreSQL; SQLite read transactions
	// already pin a snapshot. The transaction is read-only and rolled back:
	// rebuild never writes.
	txOpts := &sql.TxOptions{ReadOnly: true}
	if db.Dialector.Name() == "postgres" {
		// PostgreSQL's default read-committed would re-snapshot per query;
		// SQLite read transactions pin a snapshot at any level, and its
		// driver rejects explicit isolation levels it cannot honour.
		txOpts.Isolation = sql.LevelRepeatableRead
	}
	tx := db.WithContext(ctx).Begin(txOpts)
	if tx.Error != nil {
		return fmt.Errorf("cache rebuild: begin snapshot: %w", tx.Error)
	}
	defer tx.Rollback()
	db = tx

	// ── Phase A: bulk DB queries ───────────────────────────────────────────

	// A1. All alive nodes.
	var nodes []model.Node
	if err := db.WithContext(ctx).Where("alive = ? AND archived_at IS NULL", true).Find(&nodes).Error; err != nil {
		return err
	}
	// A1b. Freshness gate.
	//
	// nodes.alive is only rewritten when a node is actually probed, and
	// representative probing deliberately skips most members of a large
	// shared-egress group (checker.batchAliveDecision). A member that stops
	// being picked therefore keeps the verdict of its last check forever --
	// together with the score, grade and latency snapshot taken then.
	// Measured 2026-11-25: 61 of 256 alive CF entries had not been checked for
	// over 12h; two of them still carried grade=S and score 0.86 while the
	// endpoint answered an Akamai 400 and could no longer reach the Worker at
	// all. Silence is not evidence of death, but it is evidence of absence, so
	// a node stays in distribution only while its own measurement is young
	// enough to still describe it. Nodes never probed are kept: a fresh ingest
	// has no evidence yet and the checker picks it up shortly. 0 disables it.
	values, err := settings.Load(ctx, db, "node_max_stale_hours", "node_distribute_filter", "node_distribute_filter_hard_ban", "check_speed_refresh_hours")
	if err != nil {
		return err // keep the previous snapshot, including its distribution filter
	}
	// A7. Distribution filter expression (empty = no filter). Compile it
	// once up front: a broken expression aborts the rebuild and keeps
	// the previous snapshot (with its working filter) instead of
	// failing open per node (audit 5-5).
	distributeFilterExpr := values["node_distribute_filter"]
	// Legacy rows may hold a whitespace-only filter written before the
	// handler normalised it; treat that as "no filter" (audit A13).
	if strings.TrimSpace(distributeFilterExpr) == "" {
		distributeFilterExpr = ""
	}
	if distributeFilterExpr != "" {
		if err := filter.ValidateBool(distributeFilterExpr, filter.NodeFilterEnv{}); err != nil {
			log.Warn().Err(err).Msg("cache rebuild: distribute filter does not compile; keeping previous snapshot")
			return fmt.Errorf("cache rebuild: invalid node_distribute_filter: %w", err)
		}
	}
	maxStaleHours := values.Int("node_max_stale_hours", defaultMaxStaleHours)
	if !settings.ValidLimit("node_max_stale_hours", maxStaleHours) {
		log.Warn().Msg("cache: invalid stale window; using default")
		maxStaleHours = defaultMaxStaleHours
	}
	if maxStaleHours > 0 {
		cutoff := time.Now().Add(-time.Duration(maxStaleHours) * time.Hour)
		kept := nodes[:0]
		for i := range nodes {
			if t := nodes[i].LastDirectCheckAt; t != nil && t.Before(cutoff) {
				continue
			}
			kept = append(kept, nodes[i])
		}
		if dropped := len(nodes) - len(kept); dropped > 0 {
			log.Info().Int("dropped", dropped).Int("kept", len(kept)).
				Int("max_stale_hours", maxStaleHours).
				Msg("cache: stale nodes excluded from distribution")
		}
		nodes = kept
	}
	if len(nodes) == 0 {
		c.swap(map[string]*tagSubCache{"": {
			entries:  map[uuid.UUID]*NodeCacheEntry{},
			byRegion: map[string][]*NodeCacheEntry{},
		}})
		log.Info().Msg("cache: rebuild complete (no alive nodes)")
		return nil
	}

	nodeIDs := make([]uuid.UUID, len(nodes))
	nodeByID := make(map[uuid.UUID]*model.Node, len(nodes))
	for i := range nodes {
		n := &nodes[i]
		nodeIDs[i] = n.ID
		nodeByID[n.ID] = n
	}
	const batchSize = 10000

	// A2. Checker tags that have completed runs. Only the tag set is
	// consumed (Phase B builds one sub-cache per tag), so read distinct
	// tags instead of resolving each tag's latest run id.
	var runTags []string
	// A failed read would silently drop every tag that only exists through its
	// runs, and a missing tag is an empty cache further down, not an error.
	if err := db.WithContext(ctx).Raw(`
		SELECT DISTINCT checker_tag FROM checker_runs
	`).Scan(&runTags).Error; err != nil {
		return fmt.Errorf("latest checker runs: %w", err)
	}
	latestRunByTag := make(map[string]struct{}, len(runTags))
	for _, tag := range runTags {
		latestRunByTag[tag] = struct{}{}
	}

	// A4. All node_tag_scores rows – used for per-tag scores in cache entries.
	var tagScores []model.NodeTagScore
	for _, batch := range chunkUUIDs(nodeIDs, batchSize) {
		var batchScores []model.NodeTagScore
		if err := db.WithContext(ctx).Where("node_id IN ?", batch).Find(&batchScores).Error; err != nil {
			return fmt.Errorf("cache rebuild: query tag scores: %w", err)
		}
		tagScores = append(tagScores, batchScores...)
	}
	tagScoreMap := make(map[uuid.UUID]map[string]float64, len(nodes))
	for _, ts := range tagScores {
		if tagScoreMap[ts.NodeID] == nil {
			tagScoreMap[ts.NodeID] = make(map[string]float64)
		}
		tagScoreMap[ts.NodeID][ts.CheckerTag] = ts.Score
	}

	// A4b. Latest initial-check latency per (node, tag) – exposes Latency to filter expressions.
	type latencyRow struct {
		NodeID     uuid.UUID `gorm:"column:node_id"`
		CheckerTag string    `gorm:"column:checker_tag"`
		LatencyMs  int       `gorm:"column:latency_ms"`
	}
	var latencyRows []latencyRow
	for _, batch := range chunkUUIDs(nodeIDs, batchSize) {
		var batchRows []latencyRow
		if err := db.WithContext(ctx).Raw(rebuildLatencySQL(db.Dialector.Name()), batch).Scan(&batchRows).Error; err != nil {
			return fmt.Errorf("cache rebuild: query latest initial checks: %w", err)
		}
		latencyRows = append(latencyRows, batchRows...)
	}
	latestLatencyByTag := make(map[uuid.UUID]map[string]int, len(nodes))
	for _, r := range latencyRows {
		if latestLatencyByTag[r.NodeID] == nil {
			latestLatencyByTag[r.NodeID] = make(map[string]int)
		}
		latestLatencyByTag[r.NodeID][r.CheckerTag] = r.LatencyMs
	}

	// A5. Latest deep check per (node, tag).
	// Speed evidence window matches scoring: max(2*refresh, 7d).
	speedCutoff := time.Now().UTC().Add(-speedEvidenceWindow(values.Int("check_speed_refresh_hours", 168)))

	type deepRow struct {
		NodeID          uuid.UUID  `gorm:"column:node_id"`
		CheckerTag      string     `gorm:"column:checker_tag"`
		StreamingResult string     `gorm:"column:streaming_result"`
		SpeedKbps       int        `gorm:"column:speed_kbps"`
		SpeedCheckedAt  *time.Time `gorm:"column:speed_checked_at"`
		CheckedAt       time.Time  `gorm:"column:checked_at"`
		PathCheckedAt   *time.Time `gorm:"column:path_checked_at"`
		// Metadata carries path_ok from the checker's data-path verification.
		// The JSON is read as text and probed for the one key distribution
		// needs; the column holds unrelated keys too.
		Metadata string `gorm:"column:metadata"`
	}
	var deepRows []deepRow
	for _, batch := range chunkUUIDs(nodeIDs, batchSize) {
		var batchRows []deepRow
		// Separate latest-row lookups, because the fields have different
		// cadences. Streaming results are refreshed every deep round; a throughput
		// reading is taken once per check_speed_refresh_hours. Taking one row by
		// MAX(checked_at) therefore always returned speed_kbps = 0 — the newest
		// round is a latency-only one — and the speed tag vanished from every name.
		// Measured 2026-12-05: 478 alive nodes carried a reading, but only 5 of the
		// 120 distributed nodes showed one in their name.
		if err := db.WithContext(ctx).
			Raw(rebuildDeepSQL(db.Dialector.Name()), batch, batch, dbtime.Value(db, speedCutoff), batch).Scan(&batchRows).Error; err != nil {
			return fmt.Errorf("cache rebuild: query latest deep checks: %w", err)
		}
		deepRows = append(deepRows, batchRows...)
	}
	latestDeepByTag := make(map[uuid.UUID]map[string]deepRow, len(nodes))
	for _, r := range deepRows {
		if latestDeepByTag[r.NodeID] == nil {
			latestDeepByTag[r.NodeID] = make(map[string]deepRow)
		}
		latestDeepByTag[r.NodeID][r.CheckerTag] = r
	}

	// A6. Node–source JOIN for filter/sponsor enrichment.
	type nodeSourceJoin struct {
		NodeID uuid.UUID `gorm:"column:node_id"`
		model.Source
	}
	var joinRows []nodeSourceJoin
	for _, batch := range chunkUUIDs(nodeIDs, batchSize) {
		var batchRows []nodeSourceJoin
		if err := db.WithContext(ctx).
			Table("node_sources ns").
			Select("ns.node_id, s.*").
			Joins("JOIN sources s ON s.id = ns.source_id").
			Where("ns.node_id IN ?", batch).
			Scan(&batchRows).Error; err != nil {
			return fmt.Errorf("cache rebuild: query source details: %w", err)
		}
		joinRows = append(joinRows, batchRows...)
	}
	sourcesByNode := make(map[uuid.UUID][]model.Source)
	sourceIDsByNode := make(map[uuid.UUID][]string)
	priorityByNode := make(map[uuid.UUID]int)
	originByNode := make(map[uuid.UUID]string)
	for _, r := range joinRows {
		sourcesByNode[r.NodeID] = append(sourcesByNode[r.NodeID], r.Source)
		sourceIDsByNode[r.NodeID] = append(sourceIDsByNode[r.NodeID], r.Source.ID.String())
		if cur, ok := priorityByNode[r.NodeID]; !ok || r.Source.Priority > cur {
			priorityByNode[r.NodeID] = r.Source.Priority
		}
		if model.OriginRank(r.Source.Origin) > model.OriginRank(originByNode[r.NodeID]) {
			originByNode[r.NodeID] = r.Source.Origin
		}
	}

	// A7. Distribution filter expression (empty = no filter). Compile it
	// once up front: a broken expression aborts the rebuild and keeps
	// the previous snapshot (with its working filter) instead of
	// failing open per node (audit 5-5).
	// Hard ban: a filter hit excludes the node from every role,
	// including chain entry (audit 5-3). Default off preserves the
	// documented relay exception for plaintext CN entries.
	filterHardBan := values["node_distribute_filter_hard_ban"] == "1" ||
		strings.EqualFold(values["node_distribute_filter_hard_ban"], "true")

	sponsorSvc := sponsorPkg.NewService(db)
	// Load the sponsor rules once for this rebuild: matching runs per tag × node,
	// and each call used to re-read the table and the default text.
	sponsorMatcher, err := sponsorSvc.Snapshot(ctx)
	if err != nil {
		return fmt.Errorf("cache rebuild: query sponsors: %w", err)
	}

	// A8. Pre-parse clash proxy JSON once per node – shared across all tags.
	sharedProxy := make(map[uuid.UUID]*node.ProxyNode, len(nodes))
	sharedRawConfig := make(map[uuid.UUID]map[string]any, len(nodes))
	for i := range nodes {
		n := &nodes[i]
		var rc map[string]any
		if err := json.Unmarshal([]byte(n.Raw), &rc); err == nil {
			// Emit IPv4 when probes already dial it and clients cannot reach
			// the raw v6 entry; RewriteIPv6RawServer shares this rule across
			// rebuild, preview and search (F1-2).
			rc = filter.RewriteIPv6RawServer(rc, n.Server)
			sharedRawConfig[n.ID] = rc
			if pn, err := node.New(rc); err == nil {
				sharedProxy[n.ID] = pn
			} else {
				log.Warn().Err(err).Str("node_id", n.ID.String()).Msg("cache: node.New failed")
			}
		} else {
			log.Warn().Err(err).Str("node_id", n.ID.String()).Msg("cache: unmarshal raw failed")
		}
	}

	// Which nodes dial a Worker we operate. The raw-name convention (CF-*) is not
	// reliable: sources that name entries by scan position produced HKG-055 and
	// HKG-057, which are real self-built Worker entries but were counted as
	// third-party. That let HK ship 6 entries (4 under the per-Worker cap plus 2
	// under the per-path cap) and gave two of them third-party treatment.
	// The host list is the panel field deployments already maintain, so custom
	// domain entries are covered without guessing from the hostname suffix.
	workerHosts, workerAccounts, err := loadWorkerHosts(db.WithContext(ctx))
	if err != nil {
		return fmt.Errorf("cache rebuild: query worker hosts: %w", err)
	}
	workerEntryByNode := make(map[uuid.UUID]bool, len(nodes))
	workerSNIByNode := make(map[uuid.UUID]string, len(nodes))
	for i := range nodes {
		n := &nodes[i]
		// Host extraction mirrors attribution (NodeHost): servername,
		// then sni, then host — reading only servername missed
		// sni-only Worker shapes (audit 5-6).
		sni := ""
		for _, k := range []string{"servername", "sni", "host"} {
			if v, ok := sharedRawConfig[n.ID][k].(string); ok && strings.TrimSpace(v) != "" {
				sni = v
				break
			}
		}
		if sni == "" {
			// Nested ws-opts Host header shape: the Worker host may
			// live only there.
			if ws, ok := sharedRawConfig[n.ID]["ws-opts"].(map[string]any); ok {
				if headers, ok := ws["headers"].(map[string]any); ok {
					for _, k := range []string{"Host", "host"} {
						if v, ok := headers[k].(string); ok && strings.TrimSpace(v) != "" {
							sni = v
							break
						}
					}
				}
			}
		}
		workerSNIByNode[n.ID] = cfhost.NormalizeHost(sni)
		workerEntryByNode[n.ID] = isWorkerEntry(n.Server, sni, sourcesByNode[n.ID], workerHosts)
	}

	// Source infos are tag-independent: build once per node instead of
	// once per (tag, node) in the Phase B loop.
	srcInfosByNode := make(map[uuid.UUID][]filter.SourceInfo, len(nodes))
	for id, srcs := range sourcesByNode {
		srcInfosByNode[id] = buildSourceInfos(srcs)
	}

	// ── Phase B: per-tag sub-caches ───────────────────────────────────────
	// Build the set of tags to cache: from cfg.Checkers + tags with runs.
	// Membership is based on the global alive verdict. A node with no score
	// for a tag still enters that tag's cache, but the distribution score
	// floor prevents an unmeasured node from being shipped.
	tagSet := make(map[string]struct{})
	for _, entry := range cfg.Checkers {
		if entry.Tag != "" {
			tagSet[entry.Tag] = struct{}{}
		}
	}
	for tag := range latestRunByTag {
		tagSet[tag] = struct{}{}
	}
	tagSet["default"] = struct{}{} // always include the default tag

	// Accounts whose Workers daily quota is spent cannot serve right now, but
	// the nodes behind them are not broken: the account is. Keep them out of the
	// subscription so it does not advertise endpoints that answer 429, without
	// writing that outage into the node's own health - rotation keys on time
	// since last success, so a quota blip recorded as failure would keep the
	// whole fleet out for hours after the quota reset.
	exhaustedAccounts, err := cfquota.ExhaustedSet(db.WithContext(ctx))
	if err != nil {
		return fmt.Errorf("cache rebuild: read exhausted accounts: %w", err)
	}
	// A disabled account serves nothing (audit 5-11): its nodes leave
	// distribution exactly like an exhausted account's.
	disabledAccounts := make(map[uuid.UUID]struct{})
	{
		var disabledIDs []uuid.UUID
		if err := db.WithContext(ctx).Model(&model.CFAccount{}).
			Where("enabled = ?", false).Pluck("id", &disabledIDs).Error; err != nil {
			return fmt.Errorf("cache rebuild: read disabled accounts: %w", err)
		}
		for _, id := range disabledIDs {
			disabledAccounts[id] = struct{}{}
		}
	}

	// Every DB read is done; release the snapshot before the CPU-bound
	// per-tag build instead of holding a connection through it.
	tx.Rollback()

	filterEvalErrors := 0
	var firstFilterEvalErr error
	newTags := make(map[string]*tagSubCache, len(tagSet)+1)
	for tag := range tagSet {
		entries := make(map[uuid.UUID]*NodeCacheEntry)
		byRegion := make(map[string][]*NodeCacheEntry)

		for i := range nodes {
			n := &nodes[i]
			// 2026-11-15: gate on nodes.alive (maintained by batchAliveDecision)
			// instead of latest-run membership. Under representative probing a
			// node is only PROBED when it is its server's representative —
			// requiring membership in the latest run would drop every non-
			// representative from the subscription within one round (observed:
			// CF-JP-02/03 vanished from the JP group at 16:36 while alive).
			// A1 already filtered alive=true; a failed latest check flips
			// nodes.alive=false at post time, so dead nodes still exit here.

			accountOut := false
			if n.CFAccountID != nil {
				_, accountOut = exhaustedAccounts[*n.CFAccountID]
				if _, disabled := disabledAccounts[*n.CFAccountID]; disabled {
					accountOut = true
				}
			} else if sni := workerSNIByNode[n.ID]; sni != "" {
				// Fresh ingest may have CFAccountID=nil; use the same unique-owner
				// rule as attribution (longest host wins, ties unattributed) so a
				// shared or overlapping SNI is not dropped for a disabled claimant.
				if id, ok := cfhealth.MatchHost(sni, workerAccounts); ok {
					if _, quotaOut := exhaustedAccounts[id]; quotaOut {
						accountOut = true
					}
					if _, disabled := disabledAccounts[id]; disabled {
						accountOut = true
					}
				}
			}
			if accountOut {
				continue
			}

			dc := latestDeepByTag[n.ID][tag]
			streaming := decodeStreaming(dc.StreamingResult)
			if !dc.CheckedAt.IsZero() && time.Since(dc.CheckedAt) > PathVerdictMaxAge {
				// Unlock evidence far older than the node's alive evidence
				// (deep stopped, initial kept succeeding) must not keep
				// vouching for services (reaudit5 M4).
				streaming = nil
			}
			// Defensive: legacy rows may carry non-canonical regions
			// ("cn", " HK ") that would split quota blocks and bypass
			// exact-match exclusions (B3-S6).
			region := normalizeRegion(n.Region)
			applyAIGate(region, streaming)
			score := tagScoreMap[n.ID][tag]

			srcInfos := srcInfosByNode[n.ID]
			latency, hasLatency := latestLatencyByTag[n.ID][tag]
			nodeEnv := filter.NewNodeEnv(filter.NodeEnvInputs{
				Server:         n.Server,
				Protocol:       n.Protocol,
				Password:       n.Password,
				Hash:           n.Hash,
				Region:         region,
				Alive:          n.Alive,
				Score:          score,
				Latency:        latency,
				HasLatency:     hasLatency,
				SourceIDs:      sourceIDsByNode[n.ID],
				Sources:        srcInfos,
				RawConfig:      sharedRawConfig[n.ID],
				Streaming:      streaming,
				SourcePriority: priorityByNode[n.ID],
			})

			chainEntryOnly := false
			if distributeFilterExpr != "" {
				excluded, err := filter.EvalBool(distributeFilterExpr, nodeEnv)
				if err != nil {
					// Fail closed: an unevaluable node is excluded, not
					// waved through (audit 5-5). Errors are counted and
					// summarised once per rebuild instead of one Warn
					// per node per tag.
					filterEvalErrors++
					if firstFilterEvalErr == nil {
						firstFilterEvalErr = err
					}
					continue
				}
				if excluded {
					// The exit filter rejected this node, but a domestic node
					// with credentials can still serve as a chain entry: the
					// client reaches it as a relay and the exit does the
					// egress, so the entry's plaintext hop never sees content.
					// Keep it in cache flagged as entry-only — unless the
					// operator set the hard ban, which excludes every role
					// (audit 5-3).
					if !filterHardBan && chainEntryCandidate(n, sharedRawConfig[n.ID]) {
						chainEntryOnly = true
					} else {
						continue
					}
				}
			}

			entry := &NodeCacheEntry{
				ID:                n.ID,
				Hash:              n.Hash,
				Server:            n.Server,
				Protocol:          n.Protocol,
				Raw:               n.Raw,
				Score:             score,
				Grade:             n.Grade,
				Confidence:        n.Confidence,
				EffLatencyMs:      n.EffLatencyMs,
				Region:            region,
				RegionSource:      n.RegionSource,
				Alive:             true,
				StreamingResult:   streaming,
				SpeedKbps:         dc.SpeedKbps,
				EvidenceCheckedAt: dc.CheckedAt,
				SourceIDs:         sourceIDsByNode[n.ID],
				SourcePriority:    priorityByNode[n.ID],
				Origin:            originByNode[n.ID],
				WorkerEntry:       workerEntryByNode[n.ID],
				ProxyNode:         sharedProxy[n.ID],
			}
			if dc.SpeedCheckedAt != nil {
				entry.SpeedCheckedAt = *dc.SpeedCheckedAt
			}
			entry.SponsorText = sponsorMatcher.Match(nodeEnv)
			entry.ChainEntryOnly = chainEntryOnly
			entry.TrustTier = n.TrustTier
			entry.PathChecked, entry.PathVerified = ParsePathVerdict(dc.Metadata)
			if dc.PathCheckedAt != nil {
				entry.PathCheckedAt = *dc.PathCheckedAt
			}
			if entry.PathChecked && (entry.PathCheckedAt.IsZero() || time.Since(entry.PathCheckedAt) > PathVerdictMaxAge) {
				// Expired verdict = never probed (reaudit5 M4): neither a
				// permanent ban nor a permanent pass.
				entry.PathChecked = false
				entry.PathVerified = false
			}

			entries[n.ID] = entry
			if region == "" {
				region = "unknown"
			}
			byRegion[region] = append(byRegion[region], entry)
		}

		newTags[tag] = &tagSubCache{entries: entries, byRegion: byRegion}
	}

	if filterEvalErrors > 0 {
		log.Warn().Err(firstFilterEvalErr).Int("excluded", filterEvalErrors).
			Msg("cache rebuild: filter eval errors excluded nodes (first error shown)")
	}

	newTags[""] = mergeGlobal(newTags, tagSet, nodeByID)

	// ── Phase D: atomic swap ──────────────────────────────────────────────
	c.swap(newTags)
	log.Info().
		Int("total", len(newTags[""].entries)).
		Int("tags", len(tagSet)).
		Msg("cache: rebuild complete")
	return nil
}

// mergeGlobal builds the global (tag="") view: the union of every per-tag
// entry, with the score replaced by the pool-wide average.
//
// A copy with deep evidence wins over one without it; among copies with the
// same evidence status, the newest measurement wins. Sorted tags provide a
// stable tie break for equal timestamps (audit A-09).
//
// Evidence fields merge per-field (F1-13): streaming, speed and path
// evidence are produced by different probe cadences, so whole-entry
// replacement silently dropped whichever fields the winning copy lacked.
// The winner's fields take priority; the loser fills only the gaps.
func mergeGlobal(newTags map[string]*tagSubCache, tagSet map[string]struct{}, nodeByID map[uuid.UUID]*model.Node) *tagSubCache {
	sources := make(map[uuid.UUID]globalEntrySources)
	tags := make([]string, 0, len(tagSet))
	for tag := range tagSet {
		tags = append(tags, tag)
	}
	// On equal timestamps globalEntryWins keeps the first tag.
	sort.Strings(tags)
	for _, tag := range tags {
		for id, e := range newTags[tag].entries {
			pick := sources[id]
			pick.consider(e)
			sources[id] = pick
		}
	}
	globalEntries := make(map[uuid.UUID]*NodeCacheEntry, len(sources))
	byRegion := make(map[string][]*NodeCacheEntry)
	for id, pick := range sources {
		e := pick.entry(nodeByID[id])
		globalEntries[id] = e
		region := e.Region
		if region == "" {
			region = "unknown"
		}
		byRegion[region] = append(byRegion[region], e)
	}
	return &tagSubCache{entries: globalEntries, byRegion: byRegion}
}

func copyGlobalEntry(e *NodeCacheEntry, n *model.Node) *NodeCacheEntry {
	cp := *e // copy entry; override score with the global AVG
	// The global copy must not alias the per-tag entry's mutable
	// map: published entries are read-only, and an aliased map is
	// the one place a future mutation would leak across views.
	if e.StreamingResult != nil {
		cp.StreamingResult = make(map[string]bool, len(e.StreamingResult))
		for k, v := range e.StreamingResult {
			cp.StreamingResult[k] = v
		}
	}
	if n != nil {
		cp.Score = n.Score
	}
	return &cp
}

// Keep original per-tag rows as comparison sources. A merged entry's
// timestamp cannot date evidence borrowed from another row (audit A12).
type globalEntrySources struct {
	base, path, speed, streaming *NodeCacheEntry
	// ChainEntryOnly is not a property of whichever per-tag copy became
	// the base: the distribution filter evaluates per tag, so one tag may
	// flag the node entry-only while another admits it as a full exit.
	// If ANY copy is not entry-only, the global entry is not either
	// (audit R11/A8).
	anyNonEntryOnly bool
}

// speedEvidenceWindow mirrors scoring.speedEvidenceMaxAgeFor: max(2*refresh, 7d),
// with non-positive refresh on the 7d floor and 5 years as the overflow cap.
func speedEvidenceWindow(refreshHours int) time.Duration {
	const (
		defaultWindow   = 7 * 24 * time.Hour
		maxRefreshHours = 24 * 365 * 5
	)
	if refreshHours <= 0 {
		return defaultWindow
	}
	if refreshHours > maxRefreshHours {
		refreshHours = maxRefreshHours
	}
	window := time.Duration(refreshHours) * 2 * time.Hour
	if window < defaultWindow {
		return defaultWindow
	}
	return window
}

func (s *globalEntrySources) consider(e *NodeCacheEntry) {
	if !e.ChainEntryOnly {
		s.anyNonEntryOnly = true
	}
	if globalEntryWins(s.base, e) {
		s.base = e
	}
	// Path verdicts age by the path probe row, not by a later latency-only row.
	if e.PathChecked && (s.path == nil || e.PathCheckedAt.After(s.path.PathCheckedAt)) {
		s.path = e
	}
	// Speed is dated by its own reading, not the row's deep evidence:
	// a tag that just ran a latency round must not let its week-old
	// reading outrank another tag's fresher measurement (R5).
	if e.SpeedKbps > 0 && (s.speed == nil || e.SpeedCheckedAt.After(s.speed.SpeedCheckedAt)) {
		s.speed = e
	}
	if len(e.StreamingResult) > 0 && globalEntryWins(s.streaming, e) {
		s.streaming = e
	}
}

func (s globalEntrySources) entry(n *model.Node) *NodeCacheEntry {
	merged := *s.base
	if s.anyNonEntryOnly {
		merged.ChainEntryOnly = false
	}
	// The base contributes the newest selected evidence, if any.
	// A row without evidence must not supply a check timestamp.
	if !hasDeepEvidence(s.base) {
		merged.EvidenceCheckedAt = NodeCacheEntry{}.EvidenceCheckedAt
	}
	merged.PathChecked = s.path != nil
	merged.PathCheckedAt = time.Time{}
	merged.PathVerified = false
	if s.path != nil {
		merged.PathCheckedAt = s.path.PathCheckedAt
		merged.PathVerified = s.path.PathVerified
	}
	merged.SpeedKbps = 0
	merged.SpeedCheckedAt = time.Time{}
	if s.speed != nil {
		merged.SpeedKbps = s.speed.SpeedKbps
		merged.SpeedCheckedAt = s.speed.SpeedCheckedAt
	}
	if s.streaming != nil {
		merged.StreamingResult = s.streaming.StreamingResult
	}
	// Clone the selected map and apply the global score only once.
	return copyGlobalEntry(&merged, n)
}

// globalEntryWins preserves the deep-evidence priority, then selects the
// freshest copy so an older tag cannot hide a newer recovery verdict (audit A-09).
func globalEntryWins(cur, candidate *NodeCacheEntry) bool {
	if cur == nil {
		return true
	}
	curHasEvidence := hasDeepEvidence(cur)
	candidateHasEvidence := hasDeepEvidence(candidate)
	if curHasEvidence != candidateHasEvidence {
		return candidateHasEvidence
	}
	return candidate.EvidenceCheckedAt.After(cur.EvidenceCheckedAt)
}

// hasDeepEvidence reports whether an entry carries anything that only a deep
// check can produce: unlock flags, a measured speed, or a data-path verdict.
// A path_ok=false verdict is evidence too — without it the global merge kept
// a never-checked copy and silently dropped an explicit path failure
// (audit C1). Used to decide which per-tag copy represents a node in the
// global view.
func hasDeepEvidence(e *NodeCacheEntry) bool {
	if e == nil {
		return false
	}
	return len(e.StreamingResult) > 0 || e.SpeedKbps > 0 || e.PathChecked
}

// decodeStreaming parses a JSON streaming result string into map[string]bool.
// Returns nil on empty or invalid input.
// streamingDecodeFailures counts malformed streaming_result rows so a
// corrupt row is distinguishable from "no result" in the logs (audit 6-8).
var streamingDecodeFailures atomic.Int64
var pathVerdictDecodeFailures atomic.Int64

func decodeStreaming(raw string) map[string]bool {
	if raw == "" || raw == "{}" {
		return nil
	}
	if raw == "null" {
		// Stored JSON null is corrupt/absent evidence, not an empty
		// result set; count it like other malformed rows.
		streamingDecodeFailures.Add(1)
		return nil
	}
	var m map[string]bool
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		// Throttle: a table full of bad rows must not flood the log on
		// every rebuild. First failure and every 100th are logged.
		if total := streamingDecodeFailures.Add(1); total == 1 || total%100 == 0 {
			log.Warn().Err(err).Int64("total", total).
				Msg("cache rebuild: invalid streaming result JSON")
		}
		return nil
	}
	return m
}

// applyAIGate clears access-chatgpt at READ time for a node whose measured
// exit region is not served by OpenAI. The old checker gate UPDATED the
// historical measurement rows (node_deep_checks.streaming_result) — rewriting
// evidence; a verdict now filters how the evidence is read (P1-C). The gate
// itself lives in filter.ApplyAIGate so preview/search read the same gated
// evidence distribution does (A-02).
func applyAIGate(region string, streaming map[string]bool) {
	filter.ApplyAIGate(region, streaming)
}

// buildSourceInfos converts a slice of model.Source into filter.SourceInfo values.
func buildSourceInfos(srcs []model.Source) []filter.SourceInfo {
	if len(srcs) == 0 {
		return nil
	}
	out := make([]filter.SourceData, len(srcs))
	for i, s := range srcs {
		out[i] = filter.SourceData{
			ID:         s.ID.String(),
			Type:       s.Type,
			Identifier: s.Identifier,
			Info:       s.Info,
			Status:     s.Status,
			Content:    s.Content,
			Priority:   s.Priority,
		}
	}
	return filter.BuildSourceInfos(out)
}

func chunkUUIDs(ids []uuid.UUID, batchSize int) [][]uuid.UUID {
	if len(ids) == 0 {
		return nil
	}
	if batchSize <= 0 || len(ids) <= batchSize {
		return [][]uuid.UUID{ids}
	}
	batches := make([][]uuid.UUID, 0, (len(ids)+batchSize-1)/batchSize)
	for start := 0; start < len(ids); start += batchSize {
		end := start + batchSize
		if end > len(ids) {
			end = len(ids)
		}
		batches = append(batches, ids[start:end])
	}
	return batches
}

// chainEntryCandidate reports whether a node rejected by the exit filter can
// still serve as a chain entry (domestic relay).
//
// Rationale: the exit filter excludes plaintext http/socks5 because those
// nodes would expose the whole browsing session if used as an exit. As a chain
// entry they only relay an already-encrypted tunnel to the real exit, so the
// entry hop learns nothing but "which exit this client uses". That is a
// meaningful risk reduction, not a waiver of the original rule.
//
// Requirements kept deliberately strict:
//   - region must be "CN" (the entry exists to shorten the first hop and to
//     hide the household IP from the exit side)
//   - the node must carry username+password credentials, otherwise
//     anyone could impersonate it and hijack the relay
//   - protocol must be one the chain machinery supports
func chainEntryCandidate(n *model.Node, raw map[string]any) bool {
	if normalizeRegion(n.Region) != "CN" {
		return false
	}
	switch n.Protocol {
	case "http", "socks5":
	default:
		return false
	}
	if raw == nil {
		return false
	}
	// http/socks5 authenticate with username+password only; a uuid/auth
	// field proves nothing here, and whitespace is not a credential
	// (audit 5-4).
	username, _ := raw["username"].(string)
	password, _ := raw["password"].(string)
	return strings.TrimSpace(username) != "" && strings.TrimSpace(password) != ""
}

// loadWorkerHosts collects the hostnames our Workers answer on and the account
// rows (id, node_hosts) from node_hosts in one read. A failed read must not
// reclassify custom domains.
func loadWorkerHosts(db *gorm.DB) (map[string]struct{}, []model.CFAccount, error) {
	var rows []model.CFAccount
	if err := db.Select("id", "node_hosts").Find(&rows).Error; err != nil {
		return nil, nil, err
	}
	out := make(map[string]struct{}, 8)
	for _, r := range rows {
		for _, h := range strings.Split(r.NodeHosts, ",") {
			if p := cfhost.NormalizeHost(h); p != "" {
				out[p] = struct{}{}
			}
		}
	}
	return out, rows, nil
}

// isWorkerEntry reports whether a node dials a Worker we operate.
//
// The shape test (servername present, server is an IP) alone is not enough and
// the origin test alone is not enough: our own VPS exits are self-built, have a
// servername and an IP too, and several present decoy names (cloudflare.com,
// altare.global). Treating those as Workers would move them into the CF bucket,
// which has no score floor, so a 0-scored Reality node would ship. The host
// must therefore be one of ours: registered in node_hosts, or a
// pages.dev/workers.dev name for a Worker that was just deployed.
func isWorkerEntry(server, sni string, srcs []model.Source, hosts map[string]struct{}) bool {
	selfBuilt := false
	for _, s := range srcs {
		if s.Origin == "self-built" || s.Identifier == "cf-apex-sub" {
			selfBuilt = true
			break
		}
	}
	return cfhost.IsWorkerEntry(server, sni, selfBuilt, hosts)
}

// ParsePathVerdict reads the data-path verdict the checker stored in a deep
// check's metadata.
//
// Checked is false when the key is absent, which happens for nodes the
// path-verification phase has not reached yet. Distribution must keep those:
// no evidence is not evidence of failure, the same rule the staleness gate
// follows for nodes that were never probed.
func ParsePathVerdict(metadata string) (checked, ok bool) {
	if metadata == "" || metadata == "{}" {
		return false, false
	}
	var m struct {
		PathOK *bool `json:"path_ok"`
	}
	if err := json.Unmarshal([]byte(metadata), &m); err != nil {
		if total := pathVerdictDecodeFailures.Add(1); total == 1 || total%100 == 0 {
			log.Warn().Err(err).Int64("total", total).
				Msg("cache rebuild: path verdict metadata not parseable; treating as unprobed")
		}
		return false, false
	}
	if m.PathOK == nil {
		return false, false
	}
	return true, *m.PathOK
}

// normalizeRegion canonicalises a stored region value to a two-letter
// upper-case code, dropping anything else. The checker write path
// normalises on ingest; this guards legacy rows already in the table
// (B3-S6).
// F1-21: use the shared alpha-3 mapping so legacy values retain their region.
func normalizeRegion(s string) string {
	return filter.NormalizeRegion(s)
}

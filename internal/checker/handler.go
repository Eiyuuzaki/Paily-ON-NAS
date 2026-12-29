package checker

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/api/middleware"
	"github.com/Eiyuuzaki/paily-on-nas/internal/api/response"
	"github.com/Eiyuuzaki/paily-on-nas/internal/cfquota"
	"github.com/Eiyuuzaki/paily-on-nas/internal/checkqueue"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtime"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/settings"
	nodePkg "github.com/Eiyuuzaki/paily-on-nas/internal/node"
	"github.com/Eiyuuzaki/paily-on-nas/internal/safe"
	sourcePkg "github.com/Eiyuuzaki/paily-on-nas/internal/source"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
)

// Handler implements /api/v1/check/* endpoints.
type Handler struct {
	db                 *gorm.DB
	sourceSvc          *sourcePkg.Service
	nodeSvc            *nodePkg.Service
	scoring            ScoringPort
	cache              CacheRebuildPort
	wake               chan struct{}
	dispatchMu         sync.Mutex
	dispatchIdentities map[string]map[uuid.UUID]dispatchIdentity
	ingestMu           sync.Map // short per-tag commit section, independent of scoring
	// tasks tracks detached submission processing so shutdown can wait for it
	// and so a panic inside it cannot take the process down.
	tasks *safe.Group
	// dedupe drops a byte-identical resubmission (checker-side timeout retry).
	dedupe *batchDeduper
}

type dispatchIdentity struct {
	identity RegionIdentity
	at       time.Time
}

// NewHandler creates a checker Handler. tasks may be nil, in which case
// detached work still gets panic protection but is not waited for on shutdown.
func NewHandler(
	db *gorm.DB,
	sourceSvc *sourcePkg.Service,
	nodeSvc *nodePkg.Service,
	scoring ScoringPort,
	cache CacheRebuildPort,
	tasks *safe.Group,
) *Handler {
	return &Handler{
		db:        db,
		sourceSvc: sourceSvc,
		nodeSvc:   nodeSvc,
		scoring:   scoring,
		cache:     cache,
		tasks:     tasks,
		dedupe:    newBatchDeduper(),
		wake:      make(chan struct{}, 1),
	}
}

// runDetached starts fn off the request goroutine with panic protection and,
// when a task group is configured, shutdown tracking.
func (h *Handler) runDetached(name string, fn func()) {
	if h.tasks != nil {
		h.tasks.Go(name, fn)
		return
	}
	safe.Go(name, fn)
}

// runDetachedLoop is runDetached for resident workers: a panic restarts the
// loop with backoff instead of leaving it silently dead (reaudit5 M2).
func (h *Handler) runDetachedLoop(ctx context.Context, name string, fn func()) {
	if h.tasks != nil {
		h.tasks.GoLoop(ctx, name, fn)
		return
	}
	safe.GoLoop(ctx, name, fn)
}

const (
	// maxResultsPerPost bounds one submission. A full rotation is about 1.4k
	// nodes; the cap exists to keep a runaway or hostile payload from turning
	// into a multi-minute insert.
	maxResultsPerPost = 20000

	// Measurement bounds. A checker bug (or a hand-built payload) must not be
	// able to store a value that then decides alive/dead or drags an average.
	maxCheckLatencyMs = 60_000
	maxCheckJitterMs  = 60_000
	maxCheckSpeedKbps = 1_000_000 // 1 Gbps

	// maxCheckAge bounds how far in the past a client-supplied checked_at may
	// be. A checker that held results through an outage cannot claim a
	// measurement older than this.
	maxCheckAge = 24 * time.Hour

	// duplicateBatchTTL is how long a byte-identical submission counts as a
	// retry of the previous one rather than a new round.
	duplicateBatchTTL = 30 * time.Minute
	// duplicateBatchMax bounds the dedupe map.
	duplicateBatchMax = 256
)

// batchDeduper remembers recent submission hashes so a retried POST is not
// applied twice. It is in-process on purpose: dedupe is a defence against a
// timeout retry seconds later, not a durable ledger.
type batchDeduper struct {
	mu   sync.Mutex
	seen map[[32]byte]time.Time
}

func newBatchDeduper() *batchDeduper {
	return &batchDeduper{seen: make(map[[32]byte]time.Time)}
}

// seen reports whether key was submitted within duplicateBatchTTL and records
// it. It keeps the first timestamp, so a retry never extends the window.
func (d *batchDeduper) SeenRecently(key [32]byte, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if at, ok := d.seen[key]; ok && now.Sub(at) < duplicateBatchTTL {
		return true
	}
	d.pruneLocked(now)
	d.seen[key] = now
	return false
}

// pruneLocked keeps the map bounded. It runs only when the map is at its limit,
// so the common path stays a single map lookup.
func (d *batchDeduper) pruneLocked(now time.Time) {
	if len(d.seen) < duplicateBatchMax {
		return
	}
	for k, at := range d.seen {
		if now.Sub(at) >= duplicateBatchTTL {
			delete(d.seen, k)
		}
	}
	for len(d.seen) >= duplicateBatchMax {
		var oldestKey [32]byte
		var oldest time.Time
		first := true
		for k, at := range d.seen {
			if first || at.Before(oldest) {
				oldestKey, oldest, first = k, at, false
			}
		}
		delete(d.seen, oldestKey)
	}
}

// checkRunIDFromHeader reads the optional idempotency key a checker may send.
func checkRunIDFromHeader(c *gin.Context) (uuid.UUID, bool) {
	raw := strings.TrimSpace(c.GetHeader("X-Check-Run-Id"))
	if raw == "" {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		return uuid.Nil, false
	}
	return id, true
}

// runExists returns the committed run with this id, if any, so a reused
// id can be checked against the original submission instead of silently
// acknowledged (B2-S8).
func (h *Handler) runExists(ctx context.Context, id uuid.UUID) (model.CheckerRun, bool, error) {
	var run model.CheckerRun
	err := h.db.WithContext(ctx).Where("id = ?", id).First(&run).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return run, false, nil
	}
	return run, err == nil, err
}

// onlyKnownNodes drops results whose node id does not exist. The check tables
// have no foreign key, so without this a stale id writes a row that no graph
// query can join and that cleanup only removes at the end of the retention
// window. An unavailable node lookup must be retried, not treated as permission
// to write an unvalidated batch.
// It also returns each kept node's dispatch-time identity when available
// (what was probed), with submission-time identity as fallback. The apply-time
// gate in region.go then drops evidence if identity changed after dispatch.
func (h *Handler) onlyKnownNodes(ctx context.Context, tag string, results []api.CheckResult) ([]api.CheckResult, map[uuid.UUID]RegionIdentity, error) {
	if len(results) == 0 {
		return results, nil, nil
	}
	ids := make([]uuid.UUID, 0, len(results))
	seenIDs := make(map[uuid.UUID]struct{}, len(results))
	for _, r := range results {
		id := uuid.UUID(r.NodeId)
		if id == uuid.Nil {
			continue
		}
		if _, ok := seenIDs[id]; ok {
			continue
		}
		seenIDs[id] = struct{}{}
		ids = append(ids, id)
	}
	known := make(map[uuid.UUID]struct{}, len(ids))
	identities := make(map[uuid.UUID]RegionIdentity, len(ids))
	dialect := h.db.Dialector.Name()
	for _, batch := range chunkUUIDs(ids, 5000) {
		var found []regionProbeRow
		if err := h.db.WithContext(ctx).Model(&model.Node{}).
			Select(`id,
				`+rawServerExpr("raw", "server", dialect)+` AS raw_server,
				`+sniExpr("raw", dialect)+` AS sni,
				port, protocol`).
			Where("id IN ?", batch).Scan(&found).Error; err != nil {
			return nil, nil, err
		}
		for _, row := range found {
			known[row.ID] = struct{}{}
			identities[row.ID] = RegionIdentity{RawServer: row.RawServer, SNI: row.SNI, Port: row.Port, Protocol: row.Protocol}
		}
	}
	for id := range known {
		if identity, ok := h.dispatchIdentityFor(tag, id); ok {
			identities[id] = identity
		}
	}
	kept := results[:0]
	for _, r := range results {
		if _, ok := known[uuid.UUID(r.NodeId)]; ok {
			kept = append(kept, r)
		}
	}
	return kept, identities, nil
}

// recordDispatchIdentities snapshots what the checker was actually told to
// probe. Residual: same-tag overlapping rounds overwrite; restart loses
// snapshots and falls back to submission-time identity (R15 cross-review).
func (h *Handler) recordDispatchIdentities(tag string, nodes []model.Node) {
	now := time.Now()
	h.dispatchMu.Lock()
	defer h.dispatchMu.Unlock()
	if h.dispatchIdentities == nil {
		h.dispatchIdentities = make(map[string]map[uuid.UUID]dispatchIdentity)
	}
	for existingTag, entries := range h.dispatchIdentities {
		for id, entry := range entries {
			if now.Sub(entry.at) > 48*time.Hour {
				delete(entries, id)
			}
		}
		if len(entries) == 0 {
			delete(h.dispatchIdentities, existingTag)
		}
	}
	entries := h.dispatchIdentities[tag]
	if entries == nil {
		entries = make(map[uuid.UUID]dispatchIdentity)
		h.dispatchIdentities[tag] = entries
	}
	for _, node := range nodes {
		var raw map[string]interface{}
		_ = json.Unmarshal([]byte(node.Raw), &raw)
		stringField := func(key string) string {
			if value, ok := raw[key].(string); ok {
				return value
			}
			return ""
		}
		rawServer := stringField("server")
		if rawServer == "" {
			rawServer = node.Server
		}
		sni := stringField("servername")
		if sni == "" {
			sni = stringField("sni")
		}
		entries[node.ID] = dispatchIdentity{
			identity: RegionIdentity{RawServer: rawServer, SNI: sni, Port: node.Port, Protocol: node.Protocol},
			at:       now,
		}
	}
}

func (h *Handler) dispatchIdentityFor(tag string, id uuid.UUID) (RegionIdentity, bool) {
	h.dispatchMu.Lock()
	defer h.dispatchMu.Unlock()
	entry, ok := h.dispatchIdentities[tag][id]
	if !ok || time.Since(entry.at) > 48*time.Hour {
		return RegionIdentity{}, false
	}
	return entry.identity, true
}

// clampSpeedRefreshHours bounds check_speed_refresh_hours before it is
// converted to a Duration: an absurd config int overflowed
// Duration(hours)*Hour into a negative window, marking every speed reading
// fresh (or stale) at random (audit R11/A9). The cap matches scoring's
// evidence window (24*365*5 hours); non-positive values pass through, as
// they disable the staleness filter at the call site.
func clampSpeedRefreshHours(hours int) int {
	const maxSpeedRefreshHours = 24 * 365 * 5
	if hours > maxSpeedRefreshHours {
		return maxSpeedRefreshHours
	}
	return hours
}

// clampProbationHours bounds check_dead_probation_hours before it is
// converted to a Duration, mirroring clampSpeedRefreshHours: an absurd
// stored value (settings reads do not re-validate) overflowed
// Duration(hours)*Hour past ~2.56e6 hours and produced a probation
// cutoff on the wrong side of now (R12/A-5). Negative values mean no
// probation window.
func clampProbationHours(hours int) int {
	const maxProbationHours = 24 * 365 * 5
	if hours < 0 {
		return 0
	}
	if hours > maxProbationHours {
		return maxProbationHours
	}
	return hours
}

// clampIntRange bounds v into [lo, hi]. A measurement outside the range is a
// checker bug; clamping keeps the ordering it asserts without letting the value
// distort averages or alive decisions.
func clampIntRange(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// checkTimestamp clamps a client-supplied measurement time into
// [now-maxCheckAge, now]. Absent means "stamped at submission", which is what
// every checker does today; a checker that held results through an outage can
// now say when it actually measured instead of claiming the processing time.
func checkTimestamp(at *time.Time, now time.Time) time.Time {
	if at == nil {
		return now
	}
	t := at.UTC()
	if t.After(now) {
		return now
	}
	if oldest := now.Add(-maxCheckAge); t.Before(oldest) {
		return oldest
	}
	return t
}

// Keep database details out of API responses while retaining the failing stage in logs.
func checkDBError(c *gin.Context, msg string, err error) {
	log.Error().Err(err).Msg("checker: " + msg)
	response.InternalError(c, msg)
}

// GetNodes handles GET /api/v1/check/nodes.
// Returns a tiered probe set (NOT every node) for checker to pull:
//
//	tier 1 — alive nodes: probed every round (fast failover detection)
//	tier 2 — unproven nodes (fewer than check_dead_proof_rounds initial
//	         checks, alive or not): probed every round until they either
//	         turn alive or accumulate enough failed rounds. New nodes from
//	         the fetcher start at zero checks here, so discovery is not
//	         broken by the tiering.
//	tier 3 — dead nodes: rotation, not a fixed sweep. The interval since a
//	         node's last success stretches its probe cadence (<2h every
//	         round, 2-6h every second, 6-24h every fourth, beyond that and
//	         never-successful every twelfth). A node that stops working for
//	         reasons probing cannot fix therefore costs about one probe a
//	         day instead of one per round. Rotation still writes check
//	         history, so the 4-day source-dead window keeps working.
//
// Without tiering, a pool of ~1500 nodes with ~4% alive wastes 96% of each
// round's connections on dead nodes (measured 2026-10-24: 8m24s per round).
// Tunables live in the configs table; deleting the rows restores defaults.
func (h *Handler) GetNodes(c *gin.Context) {
	// Reject a present-but-invalid run id before doing any work, urgent
	// dispatch included: silently treating it as absent bound retest
	// consumption to the legacy unbound path while the checker believed
	// its round was idempotency-keyed (audit R11/A10). PostResults has
	// always 400ed on this; GetNodes now matches.
	runID, hasID := checkRunIDFromHeader(c)
	if c.GetHeader("X-Check-Run-Id") != "" && (!hasID || runID == uuid.Nil) {
		response.BadRequest(c, "invalid check run id")
		return
	}
	// A queued round has no dependency on rotation or speed settings.
	if c.Query("mode") == "urgent" {
		h.getUrgentNodes(c)
		return
	}
	ctx := c.Request.Context()
	cfg, err := settings.Load(ctx, h.db,
		"check_dead_proof_rounds", "check_dead_probation_hours", "check_rep_per_server", "check_rep_min_group",
		"check_explore_slots", "check_unverified_min_score_pct", "check_speed_refresh_hours", "check_speed_group_top", "grade_s_min", cfquota.RetestKey, cfquota.RetestGenerationsKey, cfquota.RetestQueuedAtKey)
	if err != nil {
		checkDBError(c, "failed to read check settings", err)
		return
	}
	gradeSMin := 0.85
	if v, err := strconv.ParseFloat(strings.TrimSpace(cfg["grade_s_min"]), 64); err == nil && v > 0 && v <= 1 {
		gradeSMin = v
	} else if err != nil {
		log.Warn().Str("grade_s_min", cfg["grade_s_min"]).Msg("checker: invalid grade_s_min; using 0.85")
	}
	proofRounds := cfg.Int("check_dead_proof_rounds", 4)
	// Probation window for dead nodes. "Probe every node with fewer than
	// proofRounds checks" was meant to give a new node a fair chance, but it
	// never expired: measured 2026-11-22, 220 of 1,374 dead nodes sat under
	// proofRounds forever and were re-probed every round, each costing a full
	// 6-second timeout — that is where half of the 18.8-minute initial phase
	// went. Bounding the rule by age keeps the intent (a node that just entered
	// the pool is checked until it has evidence) and drops the cost (a node that
	// failed months ago waits for its rotation turn instead).
	proofHours := clampProbationHours(cfg.Int("check_dead_probation_hours", 24))
	// Dead-node probing is governed by rotation, not by a grace window: see the
	// dead_due CTE below. A node is re-probed on a cadence that stretches with
	// the time since its last success, so a fleet that has stopped working (a
	// quota-exhausted CF pool, say) costs one probe a day instead of one per
	// round until the archive window closes.
	// Representative probing (2026-11-15): alive nodes that share a server are
	// the same backend — one entry IP × one Worker — so their availability is
	// linked and probing all of them every round buys nothing (431 alive HKG
	// nodes = 6 entrances × 1 Worker). Probe 2 rotating representatives per
	// server per round instead; hashtext(id || slot) rotates the pick so every
	// node still gets probed every few rounds, and a server's death surfaces
	// within a couple of rounds. Servers with few alive nodes (unique origins:
	// paid airports, self-built singles) are probed in full — no redundancy to
	// exploit there. Measured on 2026-11-15 pool: alive 978 → 320 reps, script
	// checks phase 992 → ~200 (the 100-minute phase shrinks to ~25 min).
	repPerServer := cfg.Int("check_rep_per_server", 2)
	repMinGroup := cfg.Int("check_rep_min_group", 3)
	if repPerServer < 1 {
		repPerServer = 1
	}
	if repMinGroup < 0 {
		repMinGroup = 0
	}
	if proofRounds < 1 {
		proofRounds = 1
	}

	var nodes []model.Node
	// Representative probing with coverage-aware rotation (2026-11-17).
	//
	// The previous hashtext(id || 2h-bucket) rotation had two defects, both
	// measured tonight: a 44-node entry covered only 7 of its nodes in 8 hours
	// (16%), and a handful of nodes were probed in >=10 of the 12 daily rounds
	// while 93 were never probed at all. Rotation by hash is blind to how long a
	// node has actually gone without a measurement.
	//
	// New order inside each entry: nodes whose own last DIRECT measurement is
	// oldest go first (never-measured count as infinitely old), then round-robin
	// by round bucket so different representatives are picked each round. A
	// 10%-of-round random exploration slice is added on top for entries whose
	// full roster is not otherwise covered, so long-tail nodes still get
	// independent measurements instead of waiting forever.
	//
	// hashtext bucketing and window functions are PostgreSQL-specific; this
	// deployment targets PostgreSQL only.
	//
	// Bind the representatives and coverage gate first, then probation.
	exploreSlots := cfg.Int("check_explore_slots", 6)
	if exploreSlots < 0 {
		exploreSlots = 0
	}
	// Force high-score nodes with no data-path verdict into the probe set.
	//
	// Sampling cannot cover them: a large egress group only ever probes its
	// first few members, so a node deep in the group can stay unverified for
	// days while distribution ships it. Measured 2026-12-05: 243 of 736 alive
	// nodes had no verdict, and the 21 that reached a subscription all scored
	// 0.73-1.00 — the high band is exactly where an unverified node is most
	// likely to be shipped, and where a silent failure costs the most.
	//
	// 70 rather than the 0.35 distribution floor: the measured worst offender
	// sat at 0.734, and forcing the whole 0.35+ band would add 229 nodes to
	// every round. 0 disables the rule and restores pure sampling.
	unverifiedMinScorePct := cfg.Int("check_unverified_min_score_pct", 70)
	// Drop TTL-expired queue entries from the snapshot before selection:
	// the persisting prune runs at claim time, after delivery, so
	// without this an expired entry was still delivered one last round.
	retestSnapshot := cfquota.FilterExpiredRetest(cfg[cfquota.RetestKey], cfg[cfquota.RetestQueuedAtKey], time.Now())
	// F05: use generations from the same settings snapshot.
	retestGenerationsSnapshot := cfg[cfquota.RetestGenerationsKey]
	probationCutoff := time.Now().UTC().Add(-time.Duration(proofHours) * time.Hour)
	utcDay := time.Now().UTC().Format("2006-01-02")
	if err := h.db.WithContext(ctx).Raw(probeSetQuery(h.db.Dialector.Name()), repMinGroup, repPerServer, repPerServer, repMinGroup, exploreSlots, unverifiedMinScorePct > 0, unverifiedMinScorePct, gradeSMin, proofRounds, probationCutoff, retestSnapshot, utcDay).Scan(&nodes).Error; err != nil {
		checkDBError(c, "failed to query nodes", err)
		return
	}
	// B1-2: revalidate hostname servers before dispatch so a name that
	// rebounded into reserved space since ingest is not handed to the
	// checker to dial. Runs before the speed queries so excluded nodes
	// cost nothing further.
	nodes = dispatchableNodes(ctx, nodes, nodePkg.ReservedHostClasses)

	type nodeEntry struct {
		Hash     string                  `json:"hash"`
		Id       uuid.UUID               `json:"id"`
		Protocol string                  `json:"protocol"`
		Raw      *map[string]interface{} `json:"raw,omitempty"`
		Server   string                  `json:"server"`
		// NeedsSpeed tells the checker whether this node is worth a download
		// measurement this round. False means a recent reading already exists,
		// so the phase can skip it instead of re-downloading the same number.
		NeedsSpeed bool `json:"needs_speed"`
	}

	// Speed-refresh budget (2026-12-04, narrowed 2026-12-05).
	//
	// A throughput reading is expensive: eight seconds of download per node, and
	// on 2026-12-04 measuring 582 nodes that shared one Worker put 4.67 GB through
	// a single domain in 80 minutes, which Cloudflare answered with an abuse
	// report. Two independent cuts keep that from recurring:
	//
	//  1. Staleness: a node measured within check_speed_refresh_hours is skipped.
	//  2. Relevance: only nodes that can plausibly reach a subscription are
	//     measured at all. The pool holds 1050 alive nodes but distribution ships
	//     about 90, and the rest are redundant reverse proxies in front of the
	//     same few Workers. Measuring all of them spends bandwidth to learn that
	//     hop #500 is like hop #499.
	//
	// Relevance keeps the best check_speed_group_top nodes per egress_key (the
	// same grouping distribution uses: Worker+region, else server) plus every node
	// currently in the subscription. A node outside both sets is not worth a
	// download: if it later wins a distribution slot, it gets measured then.
	// 0 disables the respective filter.
	speedRefreshHours := clampSpeedRefreshHours(cfg.Int("check_speed_refresh_hours", 168))
	groupTop := cfg.Int("check_speed_group_top", 2)
	speedFresh := make(map[uuid.UUID]struct{}, len(nodes))
	speedRelevant := make(map[uuid.UUID]struct{}, len(nodes))
	if len(nodes) > 0 {
		if speedRefreshHours > 0 {
			cutoff := time.Now().UTC().Add(-time.Duration(speedRefreshHours) * time.Hour)
			var freshRows []struct{ NodeID uuid.UUID }
			if err := h.db.WithContext(c.Request.Context()).
				Model(&model.NodeDeepCheck{}).
				Select("node_id").
				// dbtime-normalised (reaudit5 L4): legacy SQLite offset rows
				// misjudge the freshness window under a bare comparison.
				Where("source = 'direct' AND speed_kbps > 0 AND "+dbtime.Column(h.db, "checked_at")+" > ?", dbtime.Value(h.db, cutoff)).
				Group("node_id").
				Scan(&freshRows).Error; err != nil {
				checkDBError(c, "failed to read speed history", err)
				return
			}
			for _, r := range freshRows {
				speedFresh[r.NodeID] = struct{}{}
			}
		}
		if h.cache != nil {
			// Nodes the subscription currently serves must be speed-tested
			// even when they rank below groupTop (CF buckets serve up to
			// the per-worker cap, secure nodes beyond the top rank):
			// union the last distribution selection (B2-S3).
			for id := range h.cache.DistributionSelection() {
				speedRelevant[id] = struct{}{}
			}
		}
		if groupTop > 0 {
			// Rank inside each egress_key exactly the way distribution groups it,
			// so the measured set is the set that can actually win a slot.
			var topRows []struct{ ID uuid.UUID }
			rankingQuery := `
				WITH eg AS (
				    SELECT id, score,
				           ` + egressKeyExpr(h.db.Dialector.Name()) + ` AS egress_key
				    FROM nodes
				    WHERE archived_at IS NULL AND alive = true AND coalesce(region,'') <> ''
				), ranked AS (
				    SELECT id, row_number() OVER (PARTITION BY egress_key
				                                  ORDER BY score DESC, id) AS rn
				    FROM eg
				)
				SELECT id FROM ranked WHERE rn <= ?`
			if err := h.db.WithContext(c.Request.Context()).Raw(rankingQuery, groupTop).Scan(&topRows).Error; err != nil {
				checkDBError(c, "failed to read speed ranking", err)
				return
			}
			for _, r := range topRows {
				speedRelevant[r.ID] = struct{}{}
			}
		}
	}

	retestAccounts := cfquota.RetestAccounts(retestSnapshot)
	retestTargets := make(map[uuid.UUID][]uuid.UUID)
	entries := make([]nodeEntry, 0, len(nodes))
	for _, n := range nodes {
		_, recentlyMeasured := speedFresh[n.ID]
		// A successful empty ranking (e.g. the first round) has no basis for
		// excluding candidates. A failed query already returned an error above.
		_, ranked := speedRelevant[n.ID]
		relevant := groupTop <= 0 || len(speedRelevant) == 0 || ranked
		e := nodeEntry{
			Hash:       n.Hash,
			Id:         n.ID,
			Protocol:   n.Protocol,
			Server:     n.Server,
			NeedsSpeed: relevant && !recentlyMeasured,
		}
		if n.Raw != "" {
			var rawMap map[string]interface{}
			if err := json.Unmarshal([]byte(n.Raw), &rawMap); err == nil {
				pinRawServer(rawMap, n.Server, n.DispatchHost)
				e.Raw = &rawMap
			}
		}
		entries = append(entries, e)
		if n.CFAccountID != nil {
			accountID := *n.CFAccountID
			if _, ok := retestAccounts[accountID]; ok {
				retestTargets[accountID] = append(retestTargets[accountID], e.Id)
			}
		}
	}

	retestTargets = cfquota.RetestTargets(retestSnapshot, retestTargets)
	// runID/hasID were validated at the top of GetNodes (audit R11/A10).
	retestRunID := uuid.Nil
	if hasID {
		retestRunID = runID
	}
	if !hasID && len(retestAccounts) > 0 {
		log.Warn().Str("tag", middleware.CheckerTagFromCtx(c)).Msg("checker: retest delivery without X-Check-Run-Id; no claim recorded, queue stays until a bound round consumes it")
	}
	h.claimRoundRetest(ctx, middleware.CheckerTagFromCtx(c), retestRunID, retestTargets, cfquota.RetestGenerations(retestGenerationsSnapshot))
	// Snapshot identities only once the dispatch is actually being sent:
	// an earlier failure must not overwrite the previous round's snapshot.
	h.recordDispatchIdentities(middleware.CheckerTagFromCtx(c), nodes)
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"nodes": entries})
}

// PostResults handles POST /api/v1/check/results.
//
// A success acknowledges the database commit. Expensive derived work stays
// asynchronous and runs under the existing per-tag lock.
func (h *Handler) PostResults(c *gin.Context) {
	// Bound the body before parsing: gin's default reader is unbounded and this
	// endpoint accepts whatever a (possibly buggy) checker posts. 8 MiB is well
	// above a full round (~1.4k nodes) and still refuses a runaway payload.
	const maxBodyBytes = 8 << 20
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, maxBodyBytes))
	if err != nil {
		// Only a genuine size overflow is a 413; a truncated upload or a
		// vanished client is not a permanent size verdict (audit 2-10).
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "request body exceeds 8 MiB"})
			return
		}
		if c.Request.Context().Err() != nil {
			return
		}
		log.Warn().Err(err).Msg("checker: failed to read results body")
		c.JSON(http.StatusBadRequest, gin.H{"error": "failed to read request body"})
		return
	}
	req, err := decodeResults(body)
	if err == errTooManyResults {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": fmt.Sprintf("too many results in one submission (max %d)", maxResultsPerPost)})
		return
	}
	if err != nil {
		response.BadRequest(c, "invalid or duplicate check result")
		return
	}
	// P2-2: hash the submitted content before unknown-node filtering; the
	// stored pair (SubmittedCount, ResultsHash) is what a reused run id is
	// checked against.
	submittedHash := resultsHash(req.Results)

	tag := middleware.CheckerTagFromCtx(c)
	runID, hasID := checkRunIDFromHeader(c)
	// A locally generated persistence ID cannot acknowledge a delivery.
	retestRunID := uuid.Nil
	if hasID {
		retestRunID = runID
	}
	if c.GetHeader("X-Check-Run-Id") != "" && (!hasID || runID == uuid.Nil) {
		response.BadRequest(c, "invalid check run id")
		return
	}
	urgent := c.GetHeader("X-Check-Urgent")
	if urgent != "" && (urgent != "1" || !hasID) {
		response.BadRequest(c, "invalid urgent run")
		return
	}
	// This lock only protects
	// check-and-commit; a failed insert is never acknowledged or remembered.
	lock, _ := h.ingestMu.LoadOrStore(tag, &sync.Mutex{})
	mu := lock.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	ctx := c.Request.Context()
	var key [32]byte
	if hasID {
		existing, exists, err := h.runExists(ctx, runID)
		if err != nil {
			checkDBError(c, "failed to check run id", err)
			return
		}
		if exists {
			// A run id is an idempotency key for ONE submission: reuse
			// with the same submitted content is a retry and succeeds
			// idempotently; reuse across tags, or with different content
			// (growth, shrinkage, or same-count substitutions), is a
			// checker bug that must surface as 409 instead of silently
			// dropping a round (P2-2). Content identity is the stored
			// (SubmittedCount, ResultsHash) pair over the raw submission.
			// Legacy rows without a hash keep the historical rule — only
			// shrinkage against the known-filtered NodeCount conflicts —
			// because their raw submission was never recorded.
			conflict := existing.CheckerTag != tag
			hashesMatched := false
			if existing.ResultsHash != "" {
				hashesMatched = existing.ResultsHash == submittedHash
				conflict = conflict ||
					existing.SubmittedCount != len(req.Results) ||
					!hashesMatched
			} else {
				conflict = conflict || existing.NodeCount > len(req.Results)
			}
			if conflict {
				warn := log.Warn().
					Str("run_id", runID.String()).
					Str("stored_tag", existing.CheckerTag).
					Str("request_tag", tag).
					Int("stored_node_count", existing.NodeCount).
					Int("request_node_count", len(req.Results)).
					Int("stored_submitted_count", existing.SubmittedCount).
					Int("request_submitted_count", len(req.Results))
				if existing.ResultsHash != "" {
					warn = warn.Bool("hashes_matched", hashesMatched)
				}
				warn.Msg("checker: run id reused with a different submission")
				c.JSON(http.StatusConflict, gin.H{"error": "check run id conflicts with committed submission"})
				return
			}
			// The first POST persisted, then consumption is best-effort:
			// if it crashed or failed between the two, this exact retry
			// is the chance to finish it instead of re-delivering the
			// retest queue for another round. Only on a content-hash
			// match, where the submitted node ids are exactly the ones
			// already persisted; the legacy no-hash rule cannot prove
			// that, so it must not consume. Idempotent: a claim already
			// consumed (or replaced by a newer round) is left alone by
			// ConsumeRetest's run binding.
			if hashesMatched {
				ids := make([]uuid.UUID, 0, len(req.Results))
				for _, r := range req.Results {
					ids = append(ids, uuid.UUID(r.NodeId))
				}
				h.consumeRoundRetest(ctx, tag, urgent == "1", retestRunID, ids)
			}
			c.JSON(http.StatusOK, gin.H{"duplicate": true, "accepted": 0})
			return
		}
	} else {
		key = sha256.Sum256(append([]byte(tag+"\x00"), body...))
		if h.dedupe.Recent(key, time.Now()) {
			c.JSON(http.StatusOK, gin.H{"duplicate": true, "accepted": 0})
			return
		}
		runID = uuid.New()
	}
	results := req.Results
	var identities map[uuid.UUID]RegionIdentity
	if len(results) > 0 {
		results, identities, err = h.onlyKnownNodes(ctx, tag, results)
		if err != nil {
			checkDBError(c, "failed to validate node ids", err)
			return
		}
		if len(results) != len(req.Results) {
			log.Warn().Str("tag", tag).Int("submitted", len(req.Results)).Int("known", len(results)).Msg("checker: dropped unknown nodes")
		}
	}
	now := time.Now().UTC()
	initial, deep, _, _, _ := h.buildCheckRecords(results, tag, runID, now)
	work, err := newWork(runID, now, results, identities)
	if err != nil {
		checkDBError(c, "failed to prepare check work", err)
		return
	}
	// persistRound overwrites NodeCount with the in-transaction persisted
	// count; SubmittedCount/ResultsHash describe the raw submission and
	// pass through untouched.
	run := model.CheckerRun{
		ID:             runID,
		CheckerTag:     tag,
		NodeCount:      len(results),
		SubmittedCount: len(req.Results),
		ResultsHash:    submittedHash,
		CompletedAt:    now,
	}
	if err := persistRound(h.db.WithContext(ctx), run, initial, deep, work, urgent == "1"); err != nil {
		if hasID {
			_, exists, checkErr := h.runExists(ctx, runID)
			if checkErr != nil {
				checkDBError(c, "failed to check run id after persistence failure", checkErr)
				return
			}
			if exists {
				c.JSON(http.StatusConflict, gin.H{"error": "check run id conflicts with committed submission"})
				return
			}
		}
		if errors.Is(err, checkqueue.ErrLease) {
			c.Status(http.StatusConflict)
			return
		}
		checkDBError(c, "failed to persist check results", err)
		return
	}
	if !hasID {
		h.dedupe.SeenRecently(key, time.Now())
	}
	h.consumeRoundRetest(ctx, tag, urgent == "1", retestRunID, persistNodeIDs(initial, deep))
	h.signalWork()

	c.Status(http.StatusNoContent)
}

// A failed evaluation is retried from the durable run, not silently skipped.
func (h *Handler) handleDeadNodes(ctx context.Context, deadIDs []uuid.UUID) error {
	if len(deadIDs) == 0 {
		return nil
	}
	const batchSize = 10000

	affectedSources := make(map[uuid.UUID]struct{})
	var mappings []model.NodeSource
	for _, batch := range chunkUUIDs(deadIDs, batchSize) {
		var batchMappings []model.NodeSource
		if err := h.db.WithContext(ctx).
			Where("node_id IN (?)", batch).
			Find(&batchMappings).Error; err != nil {
			return fmt.Errorf("read source mappings: %w", err)
		}
		mappings = append(mappings, batchMappings...)
	}
	for _, m := range mappings {
		affectedSources[m.SourceID] = struct{}{}
	}

	for sourceID := range affectedSources {
		// C-M2: this is only a pre-filter; MarkDeadAndClean re-evaluates the
		// verdict inside its transaction under sourcelock before marking dead.
		dead, err := sourcePkg.CheckNodeDead(ctx, h.db, sourceID)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				continue
			}
			return fmt.Errorf("check dead source: %w", err)
		}
		if dead {
			changed, err := h.sourceSvc.MarkDeadAndClean(ctx, sourceID)
			if err != nil {
				return fmt.Errorf("clean dead source: %w", err)
			}
			if changed {
				log.Info().Str("source_id", sourceID.String()).Msg("checker: source marked dead")
			}
		}
	}
	return nil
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

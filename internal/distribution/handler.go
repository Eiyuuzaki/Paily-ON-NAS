package distribution

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
	"github.com/Eiyuuzaki/paily-on-nas/internal/config"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/naming"
	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/format"
	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/format/links"
	node "github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
)

type clashDistributionGenerator interface {
	PushWithRegion(n *node.ProxyNode, name, region string)
	EnableRegionMainSelection()
	AddRegionMember(name, region string)
	PushFallback(n *node.ProxyNode, name string, servers []string) []string
}

type fallbackSpec struct {
	primary string
	backup  string
	name    string
}

var (
	prismaFallbackSpec  = fallbackSpec{primary: "167.179.74.253", backup: "167.179.70.109", name: "Prisma"}
	enzonicFallbackSpec = fallbackSpec{primary: "104.17.154.52", backup: "104.17.185.115", name: "Enzonic"}
)

// Handler implements the GET /{format} distribution endpoint.
type Handler struct {
	cache distributionCache
	db    *gorm.DB
	cfg   *config.Config

	// cfgMu guards the config snapshot below. One subscription request used to
	// issue ~21 single-row SELECTs against the configs table; they all read the
	// same rows, and none of those rows changes between requests.
	cfgMu     sync.RWMutex
	cfgValues map[string]string
	cfgSel    *selectionConfig
	// cfgErr remembers the last refresh failure while cfgValues is still
	// nil. Without it a failed first load set cfgExpire but the fast path
	// required cfgValues != nil, so every request bypassed the backoff and
	// retried the DB under the write lock (audit R11/A7).
	cfgErr    error
	cfgExpire time.Time
	// cfgRefreshing is non-nil while one request refreshes the snapshot
	// outside cfgMu; it is closed when that refresh publishes. Concurrent
	// requests serve the previous snapshot instead of queueing behind a
	// slow configs query (reaudit5 concurrency M3).
	cfgRefreshing chan struct{}
	// cfgLoadedAt dates the last successful config refresh. A refresh that
	// keeps failing serves the previous snapshot, but only up to
	// configSnapshotMaxAge (reaudit5 subscription M3). It is published
	// under cfgMu together with cfgValues/cfgSel and returned with them,
	// so the age cap is judged on the generation actually served even
	// when a singleflight refresh publishes mid-request.
	cfgLoadedAt time.Time
}

// configSnapshotMaxAge caps config-snapshot staleness on refresh failure:
// the TTL is 30s, so an hour of failures is a broken configs read, and
// stopgap edits (lower caps, disable plaintext) silently not applying is
// worse than a 503 that preserves clients' last subscription.
const configSnapshotMaxAge = time.Hour

// configCacheTTL bounds how stale a subscription may see a config edit. The
// panel writes are human-paced, so 30s of staleness is invisible, while the
// alternative is one query per config key per request.
const configCacheTTL = 30 * time.Second

// configFailBackoff is how long a failed refresh waits before retrying — a
// DB outage would otherwise be retried on every request.
const configFailBackoff = 5 * time.Second

// configRefreshTimeout bounds the claimer's configs query. The table is
// small; anything slower is a sick DB, and the previous snapshot (or the
// stored first-load error) is the right answer meanwhile.
const configRefreshTimeout = 10 * time.Second

// distributionCache is the cache surface Distribute needs: entry reads for
// selection and served-set publication after generation.
type distributionCache interface {
	Ready() bool
	Readiness() (cache.Readiness, time.Duration)
	Size() int
	ForTag(tag string) []*cache.NodeCacheEntry
	RecordDistributionSelection(ids map[uuid.UUID]struct{})
	RecordGeneration(format string, entries int)
}

// NewHandler creates a distribution Handler.
func NewHandler(c *cache.AliveCache, db *gorm.DB, cfg *config.Config) *Handler {
	return &Handler{cache: c, db: db, cfg: cfg}
}

// readSnapshotTimeout bounds the auxiliary-read snapshot transaction:
// five small queries on a healthy DB finish in milliseconds; anything
// near this bound is a sick DB and the request fails closed instead of
// pinning a repeatable-read snapshot (reaudit5 cross-review M2).
const readSnapshotTimeout = 30 * time.Second

// beginReadSnapshot opens the per-request read-only transaction (M2).
// PostgreSQL needs repeatable-read to pin one snapshot across queries;
// SQLite read transactions pin a snapshot at the default level and its
// driver rejects explicit levels it cannot honour.
func beginReadSnapshot(ctx context.Context, db *gorm.DB) (*gorm.DB, error) {
	opts := &sql.TxOptions{ReadOnly: true}
	if db.Dialector.Name() == "postgres" {
		opts.Isolation = sql.LevelRepeatableRead
	}
	tx := db.WithContext(ctx).Begin(opts)
	if tx.Error != nil {
		return nil, tx.Error
	}
	return tx, nil
}

// configSnapshot returns one configs-table generation and its matching selector
// knobs. Publishing both under cfgMu keeps a request from pairing new limits
// with floors and caps from the previous refresh (P1-A).
//
// The refresh itself runs OUTSIDE cfgMu under a singleflight claim
// (reaudit5 concurrency M3): previously the claiming request held the write
// lock across the configs query, so one slow refresh — DB jitter, a drained
// connection pool — stalled every subscription request even though a usable
// previous snapshot was already in memory. Now only the claimer waits on the
// DB; concurrent requests serve the previous generation, and first-load
// waiters (no generation yet) wait on the claim, not on the lock.
func (h *Handler) configSnapshot(ctx context.Context) (map[string]string, *selectionConfig, error) {
	values, sel, _, err := h.configSnapshotWithLoadedAt(ctx)
	return values, sel, err
}

// configSnapshotWithLoadedAt is configSnapshot plus the served generation's
// load time, captured under the same cfgMu hold as the values: re-reading
// cfgLoadedAt after the fact could pair an old generation with a refresh
// that published in between and slip past configSnapshotMaxAge.
func (h *Handler) configSnapshotWithLoadedAt(ctx context.Context) (map[string]string, *selectionConfig, time.Time, error) {
	// Fast path under the read lock: the common case never contends with
	// a refresh claim.
	h.cfgMu.RLock()
	if time.Now().Before(h.cfgExpire) && h.cfgValues != nil {
		values, sel, loadedAt := h.cfgValues, h.cfgSel, h.cfgLoadedAt
		h.cfgMu.RUnlock()
		return values, sel, loadedAt, nil
	}
	h.cfgMu.RUnlock()
	for {
		now := time.Now()
		h.cfgMu.Lock()
		if now.Before(h.cfgExpire) {
			if h.cfgValues != nil {
				values, sel, loadedAt := h.cfgValues, h.cfgSel, h.cfgLoadedAt
				h.cfgMu.Unlock()
				return values, sel, loadedAt, nil
			}
			if h.cfgErr != nil {
				// First load already failed: serve the stored error during
				// the backoff window instead of hammering the DB (R11/A7).
				err := h.cfgErr
				h.cfgMu.Unlock()
				return nil, nil, time.Time{}, err
			}
		}
		if h.cfgRefreshing != nil {
			if h.cfgValues != nil {
				// A refresh is in flight: serve the previous generation
				// rather than queue behind its query. Its loadedAt travels
				// with it, so Distribute still 503s once that generation
				// passes configSnapshotMaxAge.
				values, sel, loadedAt := h.cfgValues, h.cfgSel, h.cfgLoadedAt
				h.cfgMu.Unlock()
				return values, sel, loadedAt, nil
			}
			// No generation to serve yet: wait for the claim to publish,
			// then re-evaluate (fresh values, stored error, or claim anew).
			done := h.cfgRefreshing
			h.cfgMu.Unlock()
			select {
			case <-done:
				continue
			case <-ctx.Done():
				return nil, nil, time.Time{}, ctx.Err()
			}
		}
		done := make(chan struct{})
		h.cfgRefreshing = done
		h.cfgMu.Unlock()

		// Clear the claim even if the refresh panics (the panic itself
		// propagates to the HTTP recovery middleware): a wedged claim
		// would serve stale forever and hang first-load waiters.
		defer func() {
			h.cfgMu.Lock()
			if h.cfgRefreshing == done {
				h.cfgRefreshing = nil
				close(done)
			}
			h.cfgMu.Unlock()
		}()
		return h.refreshConfigSnapshot(ctx)
	}
}

// refreshConfigSnapshot is the singleflight claimer's DB read and publish.
// cfgMu is taken only to publish, never across the query. The query runs on
// a bounded context detached from the claimer's cancellation: other
// requests are waiting on (or serving stale behind) this refresh, so one
// client disconnecting must not abort it for everyone, and a hung query
// must not hold the claim past the bound.
func (h *Handler) refreshConfigSnapshot(ctx context.Context) (map[string]string, *selectionConfig, time.Time, error) {
	queryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), configRefreshTimeout)
	defer cancel()
	var rows []model.Config
	if err := h.db.WithContext(queryCtx).Select("key", "value").Find(&rows).Error; err != nil {
		h.cfgMu.Lock()
		defer h.cfgMu.Unlock()
		// Keep serving the previous snapshot: an empty map would silently fall
		// back to every built-in default and change what gets distributed. A
		// failed refresh also backs off before retrying instead of hammering
		// the DB on every request (P1-A).
		log.Warn().Err(err).Msg("distribution: config snapshot failed, keeping previous values")
		// The backoff runs from when the failure landed, not from when the
		// query started: a query slower than the backoff would otherwise
		// write an already-expired deadline and every request would retry
		// the DB (R12/B-1).
		h.cfgExpire = time.Now().Add(configFailBackoff)
		if h.cfgValues != nil {
			return h.cfgValues, h.cfgSel, h.cfgLoadedAt, nil
		}
		// Record the error so the fast path returns it during backoff
		// without re-entering the DB (audit R11/A7).
		h.cfgErr = err
		// No previous snapshot: refuse the request (503) rather than serve the
		// factory defaults, which can only widen the selection policy.
		return nil, nil, time.Time{}, err
	}
	values := make(map[string]string, len(rows))
	for _, r := range rows {
		values[r.Key] = r.Value
	}
	sel := buildSelectionConfig(values)
	loadedAt := time.Now()
	h.cfgMu.Lock()
	h.cfgValues = values
	h.cfgSel = sel
	h.cfgLoadedAt = loadedAt
	h.cfgErr = nil // clear any first-load failure (audit R11/A7)
	selectionCfg.Store(sel)
	// TTL likewise runs from query completion, so a slow refresh does not
	// publish an already-stale snapshot (R12/B-1).
	h.cfgExpire = time.Now().Add(configCacheTTL)
	h.cfgMu.Unlock()
	return values, sel, loadedAt, nil
}

// applySelectionConfig remains for tests and legacy callers; requests publish
// selection knobs together with config values through configSnapshot.
func applySelectionConfig(values map[string]string) {
	selectionCfg.Store(buildSelectionConfig(values))
}

// buildSelectionConfig constructs one clamped generation of selector knobs.
func buildSelectionConfig(values map[string]string) *selectionConfig {
	perCap := cfgInt(values, "distribute_per_egress_max", DefaultPerEgressMax)
	if perCap < 0 {
		perCap = 0
	}
	if perCap > math.MaxInt32 {
		perCap = math.MaxInt32
	}
	other := cfgFloat(values, "dist_other_min_score", DefaultOtherMinScore)
	if other < 0 {
		other = 0
	}
	if other > 1 {
		other = 1
	}
	self := cfgFloat(values, "dist_selfbuilt_min_score", DefaultSelfBuiltMinScore)
	if self < 0 {
		self = 0
	}
	if self > 1 {
		self = 1
	}
	fb := cfgFloat(values, "dist_other_fallback_min", DefaultOtherFallbackMin)
	if fb < 0 {
		fb = 0
	}
	if fb > 1 {
		fb = 1
	}
	return &selectionConfig{
		PerEgressCap:      int32(perCap),
		OtherMinScore:     other,
		FallbackMin:       fb,
		SelfBuiltMinScore: self,
		SameServerDedup:   cfgInt(values, "dist_dedupe_same_server", 1) != 0,
	}
}

// Distribute handles GET /{format} with region, filter_unlock, filter_mode params.
func (h *Handler) Distribute(
	c *gin.Context,
	formatName api.DistributeParamsFormat,
	params api.DistributeParams,
) {
	// The body carries usable node credentials; no intermediary may store
	// it (reaudit5 L2). Set before every return path below.
	c.Header("Cache-Control", "private, no-store")
	factory, ok := format.Get(string(formatName))
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "unknown format: " + string(formatName)})
		return
	}

	// A cold cache is not evidence of an empty pool. Do not let a refresh
	// replace a client's last working subscription before the first rebuild.
	if state, graceLeft := h.cache.Readiness(); state != cache.ReadinessReady {
		if state == cache.ReadinessEmptyGrace {
			// Rebuilds succeed but the pool was never non-empty: say so
			// distinctly, with a Retry-After matched to the remaining
			// grace period (capped so clients re-check for first nodes
			// reasonably soon). After the grace period a still-empty
			// pool serves a 200 empty subscription instead of 503ing
			// forever on a fresh install (reaudit5 cross-review M3).
			retry := int(graceLeft / time.Second)
			if retry < 30 {
				retry = 30
			}
			if retry > 600 {
				retry = 600
			}
			c.Header("Retry-After", strconv.Itoa(retry))
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "subscription pool is empty; waiting for first nodes"})
			return
		}
		// A healthy rebuild takes about a minute (debounce plus the
		// rebuild itself); 3s sent clients spinning against a snapshot
		// that could not exist yet (reaudit5 concurrency L2).
		c.Header("Retry-After", "30")
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "subscription snapshot not ready"})
		return
	}

	// One snapshot per request: every knob below is read from the same configs
	// table, and the snapshot refreshes at most every configCacheTTL.
	values, sel, cfgLoadedAt, err := h.configSnapshotWithLoadedAt(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "config snapshot unavailable"})
		return
	}
	// Age of the generation actually served (captured with the values
	// under cfgMu), not of whatever generation is current by now.
	if !cfgLoadedAt.IsZero() && time.Since(cfgLoadedAt) > configSnapshotMaxAge {
		c.Header("Retry-After", "60")
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "config snapshot too stale"})
		return
	}
	// The auxiliary DB reads that must describe one generation (format
	// config, origins, ECH proofs, naming, userinfo) run in one short
	// read-only transaction opened AFTER selection, below. The DNS
	// prefetch and candidate filtering used to sit inside that
	// transaction: a cold resolver cache held a repeatable-read snapshot
	// (and a pool connection) for seconds per subscription request,
	// pinning xmin and starving writers (reaudit5 cross-review M2).
	// Time-health and the worker breaker are single queries loaded
	// outside the transaction; each is its own snapshot by nature.

	// ── 1. Collect alive entries and apply unlock filter ──────────────────────
	tag := ""
	if params.Tag != nil && *params.Tag != "" {
		tag = *params.Tag
	}
	// Region restriction (B3-S3): the parameter existed in the handler
	// contract long before it existed in the spec, so ?region= was
	// silently ignored. It now restricts exits to one region and takes
	// precedence over preset region filtering.
	regionReq := ""
	if params.Region != nil && *params.Region != "" {
		regionReq = strings.ToUpper(strings.TrimSpace(*params.Region))
		if len(regionReq) != 2 || regionReq[0] < 'A' || regionReq[0] > 'Z' || regionReq[1] < 'A' || regionReq[1] > 'Z' {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "invalid region"})
			return
		}
	}
	all := h.cache.ForTag(tag)
	requireIPv4 := cfgInt(values, "dist_require_ipv4", 0) != 0

	// Unlock filter + mode. Bound both the raw input and the number of
	// distinct services before doing any per-node matching.
	var requestedUnlocks []string
	if params.FilterUnlock != nil && *params.FilterUnlock != "" {
		if len(*params.FilterUnlock) > 4096 {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "filter_unlock exceeds 4096 bytes"})
			return
		}
		seenUnlocks := make(map[string]struct{})
		for _, s := range strings.Split(*params.FilterUnlock, "|") {
			t := strings.ToLower(strings.TrimSpace(s))
			if t == "" {
				continue
			}
			if _, exists := seenUnlocks[t]; exists {
				continue
			}
			if len(requestedUnlocks) >= 64 {
				c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "filter_unlock exceeds 64 values"})
				return
			}
			seenUnlocks[t] = struct{}{}
			requestedUnlocks = append(requestedUnlocks, t)
		}
	}

	filterMode := ""
	if params.FilterMode != nil {
		filterMode = string(*params.FilterMode)
		if filterMode != "" && !params.FilterMode.Valid() {
			// An unknown mode used to fall through the switch below and
			// silently serve the unfiltered set (S6).
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "invalid filter_mode"})
			return
		}
	}
	if len(requestedUnlocks) > 0 && filterMode == "" {
		// filter_unlock without filter_mode used to fall through the
		// switch and silently serve the unfiltered set (B3-S3).
		filterMode = "select"
	}

	// Path verification gate. On by default: a node that cannot complete a
	// request is useless to a client no matter how good its latency looks.
	pathFilterEnabled := cfgInt(values, "dist_require_path_ok", 1) != 0

	// Time-of-day alive rates for the current UTC hour (pre-aggregated by cleanup).
	timeHealth, err := h.loadTimeHealth(c.Request.Context(), h.db)
	if err != nil {
		// Fail closed (reaudit5 L8): silently skipping the hourly filter
		// changes the subscription with no client signal.
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "time-health unavailable"})
		return
	}
	// Warm the DNS verdict cache in parallel (bounded, deduped by host)
	// before the candidate and chain-entry loops below consult it per
	// node: serial resolution made cold-cache subscriptions pay one
	// resolver round trip — or, on resolver failure, one 3s timeout —
	// per candidate. Only entries some loop can reach are prefetched.
	// The returned context carries the hosts the prefetch batch budget
	// (deadline/host cap) did not cover; the loops below must use it so
	// those hosts fail open at once instead of re-resolving serially.
	familyCtx := c.Request.Context()
	{
		servers := make([]string, 0, len(all))
		for _, e := range all {
			if e.TrustTier == "T0" || (e.ChainEntryOnly && e.Region != "CN") {
				continue
			}
			servers = append(servers, e.Server)
		}
		familyCtx = prefetchFamily(familyCtx, servers)
	}
	var candidates []*cache.NodeCacheEntry
	for _, e := range all {
		// T0 infrastructure is probed for observation only, never shipped.
		if e.TrustTier == "T0" {
			continue
		}
		// Entry-only nodes are relays, not exits: emitting them as standalone
		// proxies would expose the plaintext hop the exit filter rejects.
		if e.ChainEntryOnly {
			continue
		}
		// CN nodes are relays too: their egress is domestic, useless as exits,
		// and pushing the same node as both entry and exit renders duplicate
		// proxy names, which mihomo clients reject outright.
		if e.Region == "CN" {
			continue
		}
		if len(requestedUnlocks) > 0 {
			switch filterMode {
			case "select":
				// Intersection: node must unlock ALL requested services.
				if !nodeMatchesUnlocks(e, requestedUnlocks) {
					continue
				}
			case "mark":
				// Union: node must unlock AT LEAST ONE requested service.
				if !nodeMatchesAnyUnlock(e, requestedUnlocks) {
					continue
				}
			}
		}
		// Data-path filter: a node the checker probed and found unable to
		// complete a request is not an exit, whatever its score says.
		//
		// Latency probing stops at the transport, so a node whose WebSocket
		// upgrade is rejected still reports a healthy latency and keeps the
		// score an earlier round gave it — measured 2026-12-05, one held score
		// 1.000 with 78 ms while every request failed with "unexpected status:
		// 404 Not Found". Unverified nodes are kept: absence of a verdict is not
		// evidence of failure.
		if pathFilterEnabled && e.PathChecked && !e.PathVerified {
			continue
		}
		// Time-of-day filter: nodes with poor survival at this hour drop out.
		// No row in node_time_health = no data = keep (never punish new nodes).
		// Only trust the hourly rate once there are enough samples: with a 2h probe
		// cadence an hour often holds 1-3 observations, so one hiccup reads as
		// "33% alive" and silently evicts a healthy node (2026-11-17: the
		// HidenCloud self-built exit vanished from every subscription this way).
		if hc, ok := timeHealth[e.ID]; ok && hc.Total >= minHourlySamples && hc.Rate < minHourlyAliveRate {
			continue
		}
		// B1-2: revalidate DNS at distribution time — a hostname that
		// answered public at ingest can rebind into reserved space before
		// a client dials it. Resolver errors fail open (see
		// resolvesToReserved) so a DNS hiccup cannot empty subscriptions.
		if resolvesToReserved(familyCtx, e.Server) {
			continue
		}
		// Optional: drop endpoints that publish no A record. Off by default because
		// the line's IPv6 does reach them (measured 70-77ms from the NAS on the
		// v6-only Singapore trojan), so removing them wastes good capacity for any
		// client whose IPv6 works. Turn it on for v4-only audiences.
		if requireIPv4 && !reachableByFamily(familyCtx, e.Server) {
			continue
		}
		// Unencrypted / self-signed policy is applied inside SelectRegionQuota so
		// that a region with no secure node can still fall back to self-signed.
		candidates = append(candidates, e)
	}

	// ── 2. Preset-based selection ─────────────────────────────────────────────
	// Priority: explicit param > tag default_preset > global default_preset > "common"
	preset := "common"
	if p := h.cfg.DefaultPreset; p != "" {
		preset = p
	}
	if tag != "" {
		for _, e := range h.cfg.Checkers {
			if e.Tag == tag && e.DefaultPreset != "" {
				preset = e.DefaultPreset
				break
			}
		}
	}
	if params.Preset != nil && *params.Preset != "" {
		if !params.Preset.Valid() {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "invalid preset"})
			return
		}
		preset = string(*params.Preset)
	}
	switch preset {
	case "common", "all", "other":
	default:
		// A misconfigured default_preset must not silently select
		// with unknown semantics.
		log.Warn().Str("preset", preset).Msg("distribution: unknown default preset; using common")
		preset = "common"
	}
	maxDistribute := cfgInt(values, "dist_max_nodes", 200)
	// Selection knobs (per-egress cap, score floors, same-server dedupe) are
	// published atomically with the config snapshot, so these values and the
	// selector knobs used below belong to the same generation.
	cfPerWorker := cfgInt(values, "cf_per_worker_max", 4)
	otherMax := cfgInt(values, "dist_region_other_max", 16)

	// Worker circuit breaker (2026-11-18): CF nodes inherit the breaker state of
	// their Worker SNI (see internal/workerhealth). An aggregate Worker failure is
	// invisible to per-node scores — every CF node slows together and relative
	// ranking does not move — so the breaker must act here, at distribution time.
	// Node scores are NOT touched: this is a distribution decision, and when the
	// breaker returns to healthy the nodes come back with their original scores.
	var workerStates []struct {
		WorkerID string
		State    string
	}
	if err := h.db.WithContext(c.Request.Context()).Raw(
		`SELECT worker_id, state FROM worker_health WHERE state <> 'healthy'`).Scan(&workerStates).Error; err != nil {
		// Fail closed (reaudit5 L8): treating a failed breaker read as
		// healthy re-admits exactly the Workers the breaker exists to cut.
		log.Warn().Err(err).Msg("distribution: worker health query failed")
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "worker health unavailable"})
		return
	}
	// Apply the breaker per Worker, never pool-wide. worker_health is keyed by
	// Worker SNI, so a node belongs to a Worker only when it presents that SNI.
	// The previous code removed every node whose name began with CF- as soon as
	// ANY Worker opened, and zeroed the pool-wide cfPerWorker: one bad Worker
	// emptied the self-built pool from every subscription while the nodes behind
	// healthy Workers were still fine.
	openWorkers := make(map[string]struct{}, len(workerStates))
	throttledWorkers := make(map[string]struct{}, len(workerStates))
	for _, w := range workerStates {
		switch w.State {
		case "open":
			openWorkers[normalizeSNI(w.WorkerID)] = struct{}{}
		case "degraded", "half_open":
			throttledWorkers[normalizeSNI(w.WorkerID)] = struct{}{}
		}
	}

	if regionReq != "" {
		kept := candidates[:0]
		for _, e := range candidates {
			if e.Region == regionReq {
				kept = append(kept, e)
			}
		}
		candidates = kept
		if preset == "other" {
			// An explicit region wins over the preset's region exclusion.
			preset = "all"
		}
	}

	candidates = applyWorkerBreaker(candidates, openWorkers, throttledWorkers)
	allowPaid := cfgInt(values, "dist_allow_paid_selfsigned", 1) != 0
	allowPlain := cfgInt(values, "dist_allow_plaintext", 0) != 0
	fallback := cfgString(values, "dist_selfsigned_fallback", "short")
	pathMax := cfgInt(values, "dist_per_path_max", 2)
	// One selection snapshot per request: every knob the selector reads
	// comes from this generation, so a mid-request refresh cannot mix
	// floors from two configs (audit 3-2 / reaudit RA-7).
	gen := factory.NewGenerator()
	counter, _ := gen.(interface{ EntryCount() int })
	_, deferredEncoding := gen.(interface{ EmittedNames() []string })
	budget := &entryBudget{max: maxDistribute, counter: counter, deferred: deferredEncoding}

	selected := SelectRegionQuota(candidates, sel, preset, cfPerWorker, otherMax, pathMax, allowPaid, allowPlain, fallback)
	// Deferred link encoders filter unencodable protocols at push time, so
	// pre-trimming selected to maxDistribute could cut encodable nodes that
	// sit behind unencodable ones; entryBudget caps actual emitted links.
	// Sing-box also rejects some protocols at Push, and entryBudget counts
	// actual outbounds, so let its render loop continue past rejected nodes.
	if maxDistribute > 0 && !deferredEncoding && string(formatName) != "singbox" && len(selected) > maxDistribute {
		log.Info().Int("before", len(selected)).Int("max", maxDistribute).
			Msg("distribution: dist_max_nodes cap applied")
		selected = capTotalNodes(selected, maxDistribute)
	}
	log.Debug().Int("max", maxDistribute).Int("selected", len(selected)).Msg("distribution: region-quota selection")

	log.Debug().
		Str("format", string(formatName)).
		Int("candidates", len(candidates)).
		Int("selected", len(selected)).
		Msg("distribution: nodes selected")

	// ── 3. Build unlock flags and generate names, then push to generator ──────
	// Domestic (CN) survivors act as entry relays for the rest: a free node
	// reachable from a mainland line usually has to be dialled *through* a
	// domestic hop, otherwise the client times out and the node looks dead.
	// When no CN node survived, chainPlan is nil and the output is flat —
	// identical to the pre-chain behaviour.
	// Chain entries: alive CN nodes, including entry-only ones that the
	// exit filter rejected (they exist purely to relay). They pass the
	// same dialability gates as exits (B3-S2): a relay that cannot
	// complete a data-path request, has no renderable proxy, is T0, or
	// is unreachable under the IPv4 requirement must not be emitted.
	cnEntries := make([]*cache.NodeCacheEntry, 0, len(all))
	for _, e := range all {
		if e.Region != "CN" || e.ProxyNode == nil || e.TrustTier == "T0" {
			continue
		}
		if pathFilterEnabled && e.PathChecked && !e.PathVerified {
			continue
		}
		// B1-2: chain entries are dialed by clients too; same reserved
		// revalidation as the exit candidate loop above.
		if resolvesToReserved(familyCtx, e.Server) {
			continue
		}
		if requireIPv4 && !reachableByFamily(familyCtx, e.Server) {
			continue
		}
		cnEntries = append(cnEntries, e)
	}
	// Short read-only snapshot transaction for the auxiliary reads that
	// must agree with each other (reaudit5 M2), opened only now that
	// DNS/filtering/selection are done and bounded by a timeout so a
	// sick DB cannot pin the snapshot (cross-review M2). Rolled back
	// before any rendering; the defer covers early returns.
	txCtx, txCancel := context.WithTimeout(c.Request.Context(), readSnapshotTimeout)
	readTx, err := beginReadSnapshot(txCtx, h.db)
	if err != nil {
		txCancel()
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "subscription snapshot unavailable"})
		return
	}
	defer func() {
		readTx.Rollback()
		txCancel()
	}()
	fmtConfig, ferr := loadFormatConfig(txCtx, readTx, string(formatName), factory)
	if ferr != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "format config unavailable"})
		return
	}
	// Resolve source origins once for the whole batch: a subscription may emit
	// hundreds of nodes, and a per-node query would mean hundreds of round-trips
	// on the hottest request path.
	originPrefix, err := h.originPrefixResolver(txCtx, readTx, selected)
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "source origins unavailable"})
		return
	}
	// ECH is added only for this node's fresh, same-path A/B evidence.
	// DNS capability alone never enables it; source-supplied ECH is preserved.
	proofs, err := h.loadECHProofs(txCtx, readTx, selected, tag, values)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "ECH policy lookup failed"})
		log.Error().Err(err).Msg("distribution: ECH policy lookup failed")
		return
	}
	// Naming inputs are loaded once per generation: Render used to run five
	// config queries per node (thousands of round trips on a big subscription).
	nameCfg, err := naming.LoadNameConfigWithError(txCtx, readTx)
	if err != nil {
		// Fail closed (reaudit5 L8): default-template names silently
		// rename every node in the subscription.
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "naming config unavailable"})
		return
	}
	userinfo := h.subscriptionUserinfo(txCtx, readTx, selected)
	readTx.Rollback()
	txCancel()

	chainPlan, usedEntries, entryNames := buildChainPlan(
		c.Request.Context(), selected, cnEntries,
		func(e *cache.NodeCacheEntry, seq int, flags string) string {
			return naming.Render(c.Request.Context(), e, seq, flags, filterMode, preset, nameCfg)
		},
	)

	// Smart balance (C/D ·智能 load-balance groups). Config-gated, default off:
	// dist_smart_regions="HK" + dist_smart_snis="relay.example.com,dcf1-example.pages.dev".
	smartRegions := csvSetUpper(cfgString(values, "dist_smart_regions", ""))
	smartSNIs := csvSetLower(cfgString(values, "dist_smart_snis", ""))
	type smartPick struct {
		name  string
		score float64
	}
	smartBest := make(map[string]smartPick)
	// Entry relays, mains, port variants and WARP all spend the final budget.
	// Entries are emitted first so every "dialer-proxy" target exists in the
	// output before the exits that reference it (mihomo resolves by name).
	// Entry names have distinct seq values and chain planning is disabled.
	// Leave them unchanged so chainPlan references stay valid; exits and port
	// variants are uniquified against them below.
	for i, name := range entryNames {
		if !budget.left() {
			break
		}
		if i < len(usedEntries) && usedEntries[i].ProxyNode != nil {
			// A relay must not carry its own source-supplied dialer-proxy:
			// it would dangle under the rendered entry name (see chain.go).
			entryProxy := proxyWithChain(usedEntries[i].ProxyNode, "")
			if deferredEncoding && !linkEncodable(entryProxy, name, fmtConfig) {
				continue
			}
			gen.Push(entryProxy, name)
			budget.pushed()
		}
	}
	// Port redundancy: one extra dialable port per CF entry, no probe cost.
	portVariants := cfPortVariants(values)
	rg, hasRegion := gen.(interface {
		PushWithRegion(n *node.ProxyNode, name, region string)
	})
	clashGen, regionMain := gen.(clashDistributionGenerator)
	if string(formatName) != "clash" {
		regionMain = false
	}
	if regionMain {
		clashGen.EnableRegionMainSelection()
	}
	// Served-set accounting follows actual emission, not Push: synchronous
	// generators accept or reject at Push (EntryCount delta), while the
	// deferred link encoders (links/base64) only reveal failures at
	// Generate, so their pushed names are mapped back after generation.
	// Without EntryCount or EmittedNames there is no evidence of emission:
	// recording candidates as served could mark un-emitted nodes as covered,
	// while recording none leaves publishRenderedSelection's coverage guard
	// to keep the previous set.
	if counter == nil && !deferredEncoding {
		log.Warn().Str("format", string(formatName)).
			Msg("distribution: generator has no EntryCount; this run records no entries as served")
	}
	emittedCandidates := make(map[string]uuid.UUID, len(selected))
	rendered := 0
	renderedIDs := make(map[uuid.UUID]struct{}, len(selected))
	takenNames := make(map[string]struct{}, len(selected)+len(entryNames))
	for _, name := range entryNames {
		takenNames[name] = struct{}{}
	}
	attemptedMains := 0
	renderFailed := 0
	for i, sn := range selected {
		if !budget.left() {
			break
		}
		attemptedMains++
		if sn.Entry.ProxyNode == nil {
			renderFailed++
			log.Warn().Str("node_id", sn.Entry.ID.String()).Msg("distribution: entry has no proxy node; skipped")
			continue
		}
		proxy, err := proxyWithRequiredECH(proxyWithChain(sn.Entry.ProxyNode, chainPlan[i]), proofs[sn.Entry.ID])
		if err != nil {
			renderFailed++
			// A node whose ECH config cannot be rendered stays broken until its row
			// changes, so it failed the request on every poll, and one such node took
			// the whole subscription down for every client. Skip it, say so, keep
			// going. If nothing renders at all the response is still an error, so
			// clients keep their last good list instead of receiving an empty one.
			log.Warn().Err(err).Str("node_id", sn.Entry.ID.String()).Msg("distribution: ECH policy render failed; node skipped")
			continue
		}
		unlockFlags := assembleUnlockFlags(sn.Entry, requestedUnlocks, filterMode)
		// Render supplies region+seq on empty results, so prefixing cannot
		// leave a blank final name.
		name := withV6Tag(originPrefix(sn.Entry), sn.Entry) + " " + naming.Render(c.Request.Context(), sn.Entry, sn.SeqNo, unlockFlags, filterMode, preset, nameCfg)
		name = uniqueName(name, takenNames)
		if deferredEncoding && !linkEncodable(proxy, name, fmtConfig) {
			continue
		}

		// Smart balance: keep the best node per (region, account-SNI).
		if len(smartRegions) > 0 && smartRegions[sn.Entry.Region] {
			if sni := entrySNI(sn.Entry); sni != "" && smartSNIs[sni] {
				key := sn.Entry.Region + "|" + sni
				if cur, seen := smartBest[key]; !seen || sn.Entry.Score > cur.score {
					smartBest[key] = smartPick{name: name, score: sn.Entry.Score}
				}
			}
		}
		fallback, hasFallback := fallbackSpecForEntry(sn.Entry)
		logicalFallback := regionMain && clashGen != nil && hasFallback
		before := 0
		if counter != nil {
			before = counter.EntryCount()
		}
		if logicalFallback {
			servers := fallbackServers(sn.Entry, fallback)
			// dist_max_nodes caps emitted proxy leaves: a fallback group is
			// trimmed to the remaining leaf budget rather than overshooting.
			if room := budget.max - counter.EntryCount(); budget.max > 0 && room < len(servers) {
				if room <= 0 {
					continue
				}
				servers = servers[:room]
			}
			memberNames := clashGen.PushFallback(proxy, name, servers)
			for _, memberName := range memberNames {
				takenNames[memberName] = struct{}{}
			}
			clashGen.AddRegionMember(name, sn.Entry.Region)
		} else if hasRegion {
			rg.PushWithRegion(proxy, name, sn.Entry.Region)
		} else {
			gen.Push(proxy, name)
		}
		budget.pushed()
		rendered++
		if deferredEncoding {
			emittedCandidates[name] = sn.Entry.ID
		} else {
			recordRenderedEntry(renderedIDs, sn.Entry, counterAccepted(counter, before))
		}
		if logicalFallback {
			continue
		}
		// Same Worker, another TLS port: a port-level block on 443 then
		// costs one member of the group instead of the whole pool.
		// Worker identity comes from the cache (node_hosts/IsWorkerHost
		// verified), not from source origin alone: a self-built VPS with
		// a decoy SNI does not answer on CF ports (B3-S5).
		curPort, isCF := cfEntryPort(sn.Entry, sn.Entry.WorkerEntry)
		if !isCF {
			continue
		}
		for _, altPort := range portVariants {
			if !budget.left() {
				break
			}
			if altPort == curPort {
				continue
			}
			variant := withPort(proxy, altPort)
			if variant == nil {
				continue
			}
			variantName := uniqueName(name+" ("+strconv.Itoa(altPort)+")", takenNames)
			if deferredEncoding && !linkEncodable(variant, variantName, fmtConfig) {
				continue
			}
			if hasRegion {
				rg.PushWithRegion(variant, variantName, sn.Entry.Region)
			} else {
				gen.Push(variant, variantName)
			}
			budget.pushed()
			if deferredEncoding {
				emittedCandidates[variantName] = sn.Entry.ID
			}
		}
		if !deferredEncoding {
			// Variant-only acceptance still counts the node as served;
			// accounting follows actual emission.
			recordRenderedEntry(renderedIDs, sn.Entry, counterAccepted(counter, before))
		}
	}
	// Register the per-(region,SNI) winners into each region's ·智能 group.
	if sg, ok := gen.(interface {
		PushSmart(region, name string)
	}); ok && len(smartBest) > 0 {
		for _, code := range sortedKeys(smartRegions) {
			for _, sni := range sortedKeys(smartSNIs) {
				if p, found := smartBest[code+"|"+sni]; found {
					sg.PushSmart(code, p.name)
				}
			}
		}
	}

	// ── 3b. Optional standalone WARP exit ─────────────────────────────────────
	// Off by default. Unlike pool nodes it is never checked, scored or deduped:
	// it exists only so a subscription still has a working exit when every
	// measured node is gone. See warp.go for the measured limits.
	warpEnabled := cfgInt(values, "warp_enabled", 0) != 0
	warpEligible := warpEnabled && len(requestedUnlocks) == 0 &&
		(regionReq == "" || strings.ToUpper(strings.TrimSpace(warpRegion(values))) == regionReq)
	warpAccepted := false
	if warpEligible && budget.left() {
		// Entry relays were already pushed before the render loop.
		// EntryCount's total cannot prove that an exit exists; only the
		// delta proves the generator accepted WARP. Clash accepts masque,
		// while singbox/links skip masque in Push and therefore produce a
		// zero delta. Enabling WARP alone is not success.
		before := 0
		if counter != nil {
			before = counter.EntryCount()
		}
		if !deferredEncoding || linkEncodable(loadWARPNode(values), cfgString(values, "warp_name", "WARP"), fmtConfig) {
			pushWARP(values, takenNames, gen)
			budget.pushed()
			warpAccepted = counter != nil && counter.EntryCount() > before
		}
	}
	if rendered == 0 && renderFailed > 0 && renderFailed == attemptedMains && !warpAccepted {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "ECH policy render failed for every selected node"})
		return
	}

	// ── 4. Generate output ──────────────────────────────────────────────────────
	output, err := gen.Generate(fmtConfig)
	if err != nil {
		if errors.Is(err, links.ErrNoLinksEmitted) {
			log.Warn().Err(err).Str("format", string(formatName)).Msg("no nodes could be rendered in the requested format")
			c.JSON(http.StatusInternalServerError, gin.H{"error": "no nodes could be rendered in the requested format"})
			return
		}
		// The caller holds only a subscribe token; generator errors can
		// embed node credentials and internal paths. Log the cause,
		// return the category (reaudit3 storage low-8).
		log.Error().Err(err).Str("format", string(formatName)).Msg("distribution: generate failed")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "generate failed"})
		return
	}
	if emitter, ok := gen.(interface{ EmittedNames() []string }); ok {
		recordEmittedNames(renderedIDs, emittedCandidates, emitter.EmittedNames())
	}

	// Some generators accept Push calls but later omit unsupported entries.
	// singbox rejects masque entries, including WARP, so EntryCount == 0
	// means no usable output even when WARP is present. Return 500 to
	// preserve the previous subscription. WARP provides a fallback in
	// formats such as clash that can emit masque.
	// An eligible WARP fallback counts as something that was supposed to emit:
	// with an empty selection it is the only entry, singbox drops its
	// masque form, and a 200 empty config would overwrite the client's
	// last good subscription exactly as in the selected-nodes case.
	// Every format likewise refuses an empty 200 whenever nodes or WARP
	// were selected; only a genuinely empty pool with WARP off emits 200.
	if (len(selected) > 0 || warpEligible) && counter != nil && counter.EntryCount() == 0 {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "no nodes could be rendered in the requested format"})
		return
	}
	// EntryCount alone cannot prove an exit was emitted: entry relays
	// pushed before the render loop inflate it, so a clash subscription
	// whose exits were all rejected (or starved by relays eating the
	// budget) shipped a relay-only 200 that overwrote the client's last
	// working list (reaudit5 cross-review L6; the guard above used to
	// cover only singbox/deferred formats). renderedIDs records actual
	// exit acceptance per format, WARP included via warpAccepted.
	if (len(selected) > 0 || warpEligible) && counter != nil && len(renderedIDs) == 0 && !warpAccepted {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "no nodes could be rendered in the requested format"})
		return
	}
	// An empty exit set while the pool is non-empty (narrow tag/region/
	// unlock filter, quality floors, breaker) must not overwrite the
	// client's last working subscription with a 200 empty config
	// (reaudit5 M1). Only a genuinely empty global pool — reachable only
	// after a non-empty snapshot was seen, see cache.Ready — emits 200.
	if rendered == 0 && !warpAccepted && (len(all) > 0 || h.cache.Size() > 0) {
		c.Header("Retry-After", "60")
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "no nodes selected for this subscription"})
		return
	}

	contentType := contentTypeFor(string(formatName))
	if filename := cfgString(values, "filename_"+string(formatName), ""); filename != "" {
		c.Header("Content-Disposition", contentDisposition(filename))
	}
	if ui := userinfo; ui != "" {
		c.Header("Subscription-Userinfo", ui)
	}
	// Clamp legacy/hand-edited values: a negative or absurd interval in the
	// header is meaningless to clients (reaudit5 L3).
	profileInterval := cfgInt(values, "dist_profile_update_interval", 24)
	if profileInterval < 1 {
		profileInterval = 24
	}
	if profileInterval > 24*365 {
		profileInterval = 24 * 365
	}
	c.Header("Profile-Update-Interval", strconv.Itoa(profileInterval))
	c.Header("Content-Type", contentType)
	c.Status(http.StatusOK)
	n, writeErr := c.Writer.Write(output)
	if writeErr != nil || n != len(output) {
		if writeErr == nil {
			writeErr = io.ErrShortWrite
		}
		log.Warn().Err(writeErr).Int("written", n).Int("expected", len(output)).
			Msg("distribution: response write failed; skipping generation publish")
		return
	}
	// Publish only after the response is written (b07a-03): the served
	// set must describe output the client actually received, and a
	// request whose context already ended must not move it.
	publishRenderedSelectionAfterResponse(c.Request.Context().Err(), func() {
		if h.cache != nil {
			// This set drives checker speed coverage (B2-S3). Publishing failed
			// output spends probes on undelivered nodes and starves the last good set.
			publishRenderedSelection(h.cache, renderedIDs, len(selected), err)
			if counter, ok := gen.(interface{ EntryCount() int }); ok {
				h.cache.RecordGeneration(string(formatName), counter.EntryCount())
			}
		}
	})
}

func publishRenderedSelectionAfterResponse(ctxErr error, publish func()) {
	if ctxErr != nil {
		log.Debug().Err(ctxErr).Msg("skipping rendered selection publish after request context ended")
		return
	}
	publish()
}

// subscriptionUserinfo aggregates airport quota data into the
// subscription-userinfo header format understood by Clash / Sing-box /
// Shadowrocket: upload=<B>; download=<B>; total=<B>; expire=<unix seconds>.
//
// Only sources that actually report a quota (total > 0) are counted — free
// GitHub / TG sources never consume any account quota, so mixing them in
// would dilute the signal. A shrinking displayed quota therefore means
// airport nodes are carrying traffic; zero movement means everything is
// riding free nodes. Expire is the soonest expiry across all quota-bearing
// sources, so the client warns before the earliest renewal is due.
// Returns "" when no source reports a quota (header omitted entirely —
// a "0B / 0B" display would be noise).

// Origin ranking lives in model.OriginRank, shared with the cache: distribution
// and rebuild must agree on which source is the node's best one.

// originPrefixResolver loads every source origin referenced by entries in ONE
// query and returns a per-entry labeller.
//
// Distribution is the hottest request path (clients poll subscriptions), and a
// single response can contain hundreds of nodes, so the previous
// query-per-node implementation multiplied one request into hundreds of
// round-trips.
//
// Worker identity for port variants is NOT derived here: origin alone
// misclassifies self-built VPS exits as Workers (B3-S5); callers use the
// cache-computed NodeCacheEntry.WorkerEntry.
func (h *Handler) originPrefixResolver(ctx context.Context, db *gorm.DB, selected []SelectedNode) (func(*cache.NodeCacheEntry) string, error) {
	seen := make(map[string]struct{}, 64)
	ids := make([]string, 0, 64)
	for _, sn := range selected {
		if sn.Entry == nil {
			continue
		}
		for _, id := range sn.Entry.SourceIDs {
			if _, ok := seen[id]; !ok {
				seen[id] = struct{}{}
				ids = append(ids, id)
			}
		}
	}
	origin := make(map[string]string, len(ids))
	isApex := make(map[string]bool, len(ids))
	if len(ids) > 0 {
		for _, chunk := range chunkStrings(ids, 5000) {
			var rows []struct {
				ID         string
				Identifier string
				Origin     string
			}
			if err := db.WithContext(ctx).Table("sources").
				Select("id, identifier, origin").Where("id IN ?", chunk).Scan(&rows).Error; err != nil {
				// Fail closed (reaudit5 L8): falling back to [免费] for
				// every node silently relabels self-built/paid exits.
				return nil, fmt.Errorf("source origin query: %w", err)
			}
			for _, r := range rows {
				origin[r.ID] = r.Origin
				if r.Identifier == "cf-apex-sub" {
					isApex[r.ID] = true
				}
			}
		}
	}

	prefix := func(entry *cache.NodeCacheEntry) string {
		if len(entry.SourceIDs) == 0 {
			return "[免费]"
		}
		best, bestRank := "", -1
		for _, id := range entry.SourceIDs {
			if isApex[id] {
				return "[CF]"
			}
			if r := model.OriginRank(origin[id]); r > bestRank {
				bestRank, best = r, origin[id]
			}
		}
		switch best {
		case "self-built":
			if entry.ProxyNode != nil && hasSourceECH(entry.ProxyNode.ClashMap()) {
				return "[自建🔒]"
			}
			return "[自建]"
		case "paid-airport":
			return "[付费]"
		case "public-airport":
			return "[公益]"
		case "free-list":
			return "[一手]"
		case "aggregator":
			return "[聚合]"
		case "wild":
			return "[打野]"
		}
		return "[免费]"
	}
	return prefix, nil
}

func (h *Handler) subscriptionUserinfo(ctx context.Context, db *gorm.DB, selected []SelectedNode) string {
	// Aggregate only the sources behind the nodes actually served
	// (reaudit5 L7): a tag/region/unlock-filtered subscription used to
	// display the whole pool's quota and soonest expiry, numbers with no
	// relation to the delivered nodes.
	seen := make(map[string]struct{})
	ids := make([]string, 0, len(selected))
	for _, sn := range selected {
		if sn.Entry == nil {
			continue
		}
		for _, id := range sn.Entry.SourceIDs {
			if _, ok := seen[id]; !ok {
				seen[id] = struct{}{}
				ids = append(ids, id)
			}
		}
	}
	if len(ids) == 0 {
		return ""
	}
	var agg struct {
		Upload   int64
		Download int64
		Total    int64
		Expire   *int64
	}
	for _, chunk := range chunkStrings(ids, 5000) {
		var part struct {
			Upload   int64
			Download int64
			Total    int64
			Expire   *int64
		}
		if err := db.WithContext(ctx).Raw(`
		SELECT COALESCE(SUM(upload), 0)   AS upload,
		       COALESCE(SUM(download), 0) AS download,
		       COALESCE(SUM(total), 0)    AS total,
		       MIN(CASE WHEN expire > 0 THEN expire END) AS expire
		FROM sources
		WHERE status = 'active' AND total > 0 AND id IN ?
	`, chunk).Scan(&part).Error; err != nil {
			log.Warn().Err(err).Msg("distribution: subscription-userinfo query failed; header omitted")
			return ""
		}
		agg.Upload += part.Upload
		agg.Download += part.Download
		agg.Total += part.Total
		if part.Expire != nil && (agg.Expire == nil || *part.Expire < *agg.Expire) {
			agg.Expire = part.Expire
		}
	}
	if agg.Total <= 0 {
		return ""
	}
	ui := fmt.Sprintf("upload=%d; download=%d; total=%d", agg.Upload, agg.Download, agg.Total)
	if agg.Expire != nil && *agg.Expire > 0 {
		ui += fmt.Sprintf("; expire=%d", *agg.Expire)
	}
	return ui
}

// ── helpers ───────────────────────────────────────────────────────────────────

// nodeMatchesAnyUnlock returns true if the node's StreamingResult unlocks AT
// LEAST ONE of the requested services (union semantics for mark mode).
func nodeMatchesAnyUnlock(e *cache.NodeCacheEntry, unlocks []string) bool {
	services := unlockedServiceSet(e)
	for _, u := range unlocks {
		if _, ok := services[strings.ToLower(u)]; ok {
			return true
		}
	}
	return false
}

// nodeMatchesUnlocks returns true if the node's StreamingResult unlocks ALL of
// the requested services (intersection semantics for select mode).
func nodeMatchesUnlocks(e *cache.NodeCacheEntry, unlocks []string) bool {
	services := unlockedServiceSet(e)
	if len(services) == 0 {
		return false
	}
	for _, u := range unlocks {
		if _, ok := services[strings.ToLower(u)]; !ok {
			return false
		}
	}
	return true
}

func unlockedServiceSet(e *cache.NodeCacheEntry) map[string]struct{} {
	services := make(map[string]struct{}, len(e.StreamingResult))
	for service, unlocked := range e.StreamingResult {
		if unlocked {
			services[strings.ToLower(service)] = struct{}{}
		}
	}
	return services
}

// fallbackHostBoundary reports whether host is the entry domain itself or a
// subdomain of it. A lookalike suffix (enzonic.dev.example.net) must not match.
func fallbackHostBoundary(host, domain string) bool {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	domain = strings.ToLower(domain)
	return host == domain || strings.HasSuffix(host, "."+domain)
}

// fallbackSpecForEntry identifies the Prisma and Enzonic self-built nodes by
// their sponsor label or by the parsed dial-hostname — never by a substring
// scan of the raw JSON, where any unrelated field mentioning the domain (or a
// lookalike suffix) would hijack an ordinary node into the fallback branch.
func fallbackSpecForEntry(e *cache.NodeCacheEntry) (fallbackSpec, bool) {
	if e == nil {
		return fallbackSpec{}, false
	}
	if sponsor := strings.TrimSpace(e.SponsorText); sponsor != "" {
		switch {
		case strings.EqualFold(sponsor, "Prisma"):
			return prismaFallbackSpec, true
		case strings.EqualFold(sponsor, "Enzonic"):
			return enzonicFallbackSpec, true
		}
	}
	host := strings.ToLower(e.Server)
	switch {
	case fallbackHostBoundary(host, "r8lvhgnrg1wqauptn4lzw25n.nrt.prisma.build"):
		return prismaFallbackSpec, true
	case fallbackHostBoundary(host, "rin-node.enzonic.dev"):
		return enzonicFallbackSpec, true
	}
	return fallbackSpec{}, false
}

func fallbackServers(e *cache.NodeCacheEntry, spec fallbackSpec) []string {
	servers := []string{spec.primary, spec.backup}
	if e != nil && e.Server != "" && e.Server != spec.primary && e.Server != spec.backup {
		servers = append(servers, e.Server)
	}
	return servers
}

func withV6Tag(prefix string, e *cache.NodeCacheEntry) string {
	if e == nil || !strings.Contains(e.Server, ":") {
		return prefix
	}
	if strings.HasSuffix(prefix, "]") {
		return prefix[:len(prefix)-1] + "·V6]"
	}
	return prefix + "·V6"
}

// assembleUnlockFlags builds the unlock_flags string per §6 rules.
func assembleUnlockFlags(e *cache.NodeCacheEntry, requested []string, filterMode string) string {
	// No filterMode specified, or select-mode with ≤1 unlock requested → no flags shown.
	if filterMode == "" {
		return ""
	}
	if filterMode == "select" && len(requested) <= 1 {
		return ""
	}
	flags := unlockFlagsFor(e.StreamingResult, requested)
	return strings.Join(flags, " | ")
}

// unlockFlagsFor collects the services a node actually unlocked. Map
// iteration order is random and the same service may appear under
// several casings; the flag set must be deterministic and deduplicated
// or nodes rename themselves between polls (audit 3-11).
func unlockFlagsFor(streamingResult map[string]bool, requested []string) []string {
	selected := make(map[string]string)
	choose := func(svc string) {
		lower := strings.ToLower(svc)
		if current, ok := selected[lower]; !ok || svc < current {
			selected[lower] = svc
		}
	}
	if len(requested) == 0 {
		// mark mode with no specific filter: show all unlocked services.
		for svc, ok := range streamingResult {
			if ok {
				choose(svc)
			}
		}
	} else {
		for _, u := range requested {
			var match string
			found := false
			for svc, ok := range streamingResult {
				if ok && strings.EqualFold(svc, u) {
					if !found || svc < match {
						match = svc
						found = true
					}
				}
			}
			if found {
				choose(match)
			}
		}
	}
	flags := make([]string, 0, len(selected))
	for _, svc := range selected {
		flags = append(flags, capitalizeFirst(svc))
	}
	sort.Strings(flags)
	return flags
}

func capitalizeFirst(s string) string {
	if s == "" {
		return s
	}

	r, size := utf8.DecodeRuneInString(s)
	if r == utf8.RuneError && size == 1 {
		return s
	}

	return string(unicode.ToUpper(r)) + s[size:]
}

// loadFormatConfig reads a format's JSON config from DB. A missing row (never
// customised) falls back to the factory default; any other DB error is a
// failure the caller reports as 503 — it must not read as "use the default"
// (P1-A: 区分「不存在」与「故障」).
func loadFormatConfig(ctx context.Context, db *gorm.DB, formatName string, factory format.FormatFactory) (format.FormatConfig, error) {
	var row model.FormatConfig
	err := db.WithContext(ctx).First(&row, "format_name = ?", formatName).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return factory.DefaultConfig(), nil
	}
	if err != nil {
		return nil, fmt.Errorf("load format config %q: %w", formatName, err)
	}
	if row.Config == "" {
		return factory.DefaultConfig(), nil
	}
	return format.FormatConfig(row.Config), nil
}

// cfgInt reads an integer from a config snapshot, falling back to def.
func cfgInt(values map[string]string, key string, def int) int {
	raw, ok := values[key]
	if !ok {
		return def
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		// A cleared row means "back to default", matching the save-time
		// validation that skips empty values (cross-review L9).
		return def
	}
	// Boolean spellings in legacy/hand-edited rows: dist_require_ipv4=true
	// used to parse-fail into the default and silently stay off (L3).
	// Same tolerant set validateDistConfigs accepts (L9).
	switch strings.ToLower(trimmed) {
	case "true", "yes", "on":
		return 1
	case "false", "no", "off":
		return 0
	}
	v, err := strconv.Atoi(trimmed)
	if err != nil {
		return def
	}
	return v
}

// cfgFloat reads a float from a config snapshot, falling back to def.
func cfgFloat(values map[string]string, key string, def float64) float64 {
	raw, ok := values[key]
	if !ok {
		return def
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	// ParseFloat accepts "NaN" and "+Inf": a NaN floor compares false
	// against every score and silently disables the filter (audit 3-7).
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return def
	}
	return v
}

// cfgString reads a string from a config snapshot, falling back to def.
func cfgString(values map[string]string, key string, def string) string {
	if raw, ok := values[key]; ok {
		return raw
	}
	return def
}

// contentDisposition builds a Content-Disposition header value that supports
// UTF-8 filenames per RFC 6266 / RFC 5987.
// Always emits both filename= (ASCII fallback) and filename*=UTF-8” (RFC 5987
// percent-encoded, no surrounding quotes) so that clients supporting RFC 5987
// never treat the surrounding double-quotes as part of the name - which fixes
// "Paily Connect" being displayed as '"Paily Connect"' by some subscription
// clients that do not strip RFC 2183 quoting from the plain filename= token.
func contentDisposition(filename string) string {
	// ASCII fallback: replace non-ASCII and control chars with '?'. Quotes
	// and backslashes must go too — either one breaks the quoted-string
	// and can smuggle extra header parameters (audit 3-12).
	ascii := strings.Map(func(r rune) rune {
		if r > 0x7e || r < 0x20 || r == '"' || r == '\\' {
			return '?'
		}
		return r
	}, filename)

	// RFC 5987 encoding: only attr-chars stay literal.
	encoded := encodeRFC5987(filename)

	// Always emit both tokens. RFC 5987-aware clients use the encoded form;
	// legacy clients fall back to the quoted filename= token.
	return `attachment; filename="` + ascii + `"; filename*=UTF-8''` + encoded
}

// encodeRFC5987 percent-encodes s per RFC 5987: attr-chars (ALPHA, DIGIT
// and !#$&+-.^_`|~) stay literal, every other byte becomes %XX.
func encodeRFC5987(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			strings.ContainsRune("!#$&+-.^_`|~", rune(c)) {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&0x0f])
	}
	return b.String()
}

// contentTypeFor returns the appropriate HTTP Content-Type for a format.
func contentTypeFor(formatName string) string {
	switch formatName {
	case "clash":
		return "text/yaml; charset=utf-8"
	case "singbox":
		return "application/json; charset=utf-8"
	default:
		return "text/plain; charset=utf-8"
	}
}

// minHourlyAliveRate is the minimum survival rate at the request hour for a
// node to stay in the pool; nodes without any time-health rows are exempt.
const minHourlyAliveRate = 0.5

// minHourlySamples is how many observations an hour needs before its survival
// rate may filter a node out.
const minHourlySamples = 4

type hourlyHealth struct {
	Rate  float64
	Total int
}

// loadTimeHealth returns nodeID → alive rate for the current UTC hour.
func (h *Handler) loadTimeHealth(ctx context.Context, db *gorm.DB) (map[uuid.UUID]hourlyHealth, error) {
	hour := time.Now().UTC().Hour()
	var rows []struct {
		NodeID     uuid.UUID
		AliveCount int
		TotalCount int
	}
	if err := db.WithContext(ctx).Table("node_time_health").
		Select("node_id, alive_count, total_count").Where("hour = ?", hour).
		Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("time-health query: %w", err)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	m := make(map[uuid.UUID]hourlyHealth, len(rows))
	for _, r := range rows {
		if r.TotalCount <= 0 {
			continue
		}
		m[r.NodeID] = hourlyHealth{Rate: float64(r.AliveCount) / float64(r.TotalCount), Total: r.TotalCount}
	}
	return m, nil
}

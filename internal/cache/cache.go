// Package cache holds the in-process alive-node cache and implements
// checker.CacheRebuildPort via AliveCache.
package cache

import (
	"context"
	"sync"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/config"
	"github.com/Eiyuuzaki/paily-on-nas/internal/safe"
	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// NodeCacheEntry is a fully-denormalised view of one alive node.
type NodeCacheEntry struct {
	// Core node data
	ID              uuid.UUID
	Hash            string
	Server          string
	Protocol        string
	Raw             string  // compact JSON clash proxy fields
	Score           float64 // per-tag EWMA score, or nodes.score in global view
	Grade           string  // experience band derived from EffLatencyMs (S/A/B/C/D)
	Confidence      string  // evidence tier: high / medium / low / unknown
	EffLatencyMs    int     // mean latency + jitter + failure cost, in ms
	Region          string
	RegionSource    string
	Alive           bool
	StreamingResult map[string]bool // decoded from latest deep_check.streaming_result for this tag
	SpeedKbps       int             // from latest deep_check for this tag
	// SpeedCheckedAt dates the speed reading itself; it can be far older
	// than EvidenceCheckedAt (speed cadence is weekly, deep rounds are not).
	SpeedCheckedAt time.Time
	// EvidenceCheckedAt is the checked_at of the tag's latest deep row
	// (zero when the tag has no deep row); mergeGlobal uses it to choose
	// the freshest non-path evidence copy (audit A-09).
	EvidenceCheckedAt time.Time
	SourceIDs         []string // all source UUIDs that map to this node

	// 来源优先级（取该节点所有来源中的最大值）
	// 0=公益, 1=机场/付费, 2=最高
	SourcePriority int

	// Origin is the most authoritative origin among this node's sources
	// (model.OriginRank decides; empty when the node has no source row).
	// Distribution needs it BEFORE selection: self-built exits get their own
	// quality floor instead of the third-party one.
	Origin string

	// WorkerEntry is true when this node dials a Worker we operate: a
	// self-built source (or the CF apex subscription), a servername, an IP
	// server, and a host that is ours (cf_accounts.node_hosts, or a
	// pages.dev/workers.dev name). Distribution uses it for the per-Worker cap
	// and to keep such entries out of the third-party quality floor.
	// Computed in Rebuild; kept in sync with workerhealth's cohort test.
	WorkerEntry bool

	// Sponsor text (filled by sponsor step in Rebuild)
	SponsorText string

	// Pre-parsed clash proxy node, shared across all format generators.
	ProxyNode *node.ProxyNode

	// ChainEntryOnly is true when this node survived the cache only because it
	// qualifies as a chain entry (domestic relay) while the exit filter rejected
	// it. Distribution must not emit it as a standalone exit — it is used only as
	// a dialer-proxy target.
	ChainEntryOnly bool

	// TrustTier surfaces infrastructure authorization to distribution.
	// T0 entries are excluded from subscription output but still checked.
	TrustTier string

	// PathVerified is true when the checker's data-path probe completed a real
	// request through this node.
	//
	// Latency alone cannot distinguish a working node from one whose WebSocket
	// upgrade is rejected: measured 2026-12-05, a node held score 1.000 with
	// 78 ms while every request failed with "unexpected status: 404 Not Found".
	// PathChecked separates "never probed" (keep, no evidence yet) from
	// "probed and failed" (drop).
	PathChecked bool
	// PathCheckedAt dates the row that supplied path_ok, not the latest deep row.
	PathCheckedAt time.Time
	PathVerified  bool
}

// tagSubCache is the alive-node view for a single checker tag.
type tagSubCache struct {
	entries  map[uuid.UUID]*NodeCacheEntry
	byRegion map[string][]*NodeCacheEntry
}

// AliveCache is the in-process per-tag node cache.
// It implements checker.CacheRebuildPort (TriggerRebuild) and exposes
// read accessors for the distribution layer.
type AliveCache struct {
	mu        sync.RWMutex
	tags      map[string]*tagSubCache // tag → sub-cache; "" = global view
	rebuildCh chan struct{}           // capacity 1 debounce channel
	status    RebuildStatus
	// everNonEmpty records whether any published snapshot ever held a node.
	// Until it is true an empty snapshot is indistinguishable from a cold
	// start whose nodes all aged out during downtime, so it must not be
	// served as a genuine empty pool (reaudit5 M1).
	everNonEmpty bool
	// firstSuccessAt dates the first published snapshot and successes
	// counts them. Together they bound the empty-pool grace period: a
	// pool that is still empty long after the first rebuild (and after
	// several more) is genuinely empty — a fresh install with no nodes
	// yet — not a cold start, and must not 503 forever (cross-review M3).
	firstSuccessAt time.Time
	successes      int
	// distSelected is the union of node sets distribution served recently,
	// each stamped with its last serve time; checker speed relevance unions
	// it (B2-S3). A union with expiry, not last-write-wins: a narrow
	// ?region=/?tag= request must not evict the main subscription's nodes
	// from speed coverage (reaudit5 L1).
	distMu       sync.RWMutex
	distSelected map[uuid.UUID]time.Time
}

// servedSelectionTTL bounds how long a served node keeps its speed-coverage
// relevance without being served again. 24h matches the default
// Profile-Update-Interval: a node no client has polled for a full refresh
// cycle is no longer part of any live subscription.
const servedSelectionTTL = 24 * time.Hour

// RecordDistributionSelection unions the ids a distribution response just
// served into the recent served set. Called by the distribution handler
// after selection. An empty set is a no-op: it carries no coverage signal
// and must not wipe what earlier responses served.
func (c *AliveCache) RecordDistributionSelection(ids map[uuid.UUID]struct{}) {
	if len(ids) == 0 {
		return
	}
	now := time.Now().UTC()
	c.distMu.Lock()
	defer c.distMu.Unlock()
	if c.distSelected == nil {
		c.distSelected = make(map[uuid.UUID]time.Time, len(ids))
	}
	for id, at := range c.distSelected {
		if now.Sub(at) > servedSelectionTTL {
			delete(c.distSelected, id)
		}
	}
	for id := range ids {
		c.distSelected[id] = now
	}
}

// DistributionSelection returns the node set served within servedSelectionTTL.
func (c *AliveCache) DistributionSelection() map[uuid.UUID]struct{} {
	cutoff := time.Now().UTC().Add(-servedSelectionTTL)
	c.distMu.RLock()
	defer c.distMu.RUnlock()
	out := make(map[uuid.UUID]struct{}, len(c.distSelected))
	for id, at := range c.distSelected {
		if at.After(cutoff) {
			out[id] = struct{}{}
		}
	}
	return out
}

const rebuildDebounce = 3 * time.Second

// New returns an empty AliveCache wired to db and cfg.
func New(ctx context.Context, db *gorm.DB, cfg *config.Config) *AliveCache {
	c := &AliveCache{
		tags:      make(map[string]*tagSubCache),
		rebuildCh: make(chan struct{}, 1),
	}
	safe.GoLoop(ctx, "cache-rebuild-loop", func() {
		c.rebuildLoop(ctx, rebuildDebounce, func(ctx context.Context) error { return Rebuild(ctx, db, cfg, c) })
	})
	return c
}

// TriggerRebuild satisfies checker.CacheRebuildPort.
// Uses a buffered channel of capacity 1 to collapse concurrent calls into
// a single pending rebuild.
func (c *AliveCache) TriggerRebuild(_ context.Context) {
	select {
	case c.rebuildCh <- struct{}{}:
	default: // already a pending rebuild queued; discard
	}
}

// rebuildTimeout bounds one rebuild. Without a deadline a rebuild stuck on a
// query never returns, and because the loop is serial it also swallows every
// rebuild requested after it. A healthy rebuild takes about a minute.
const rebuildTimeout = 10 * time.Minute

// snapshotMaxAge caps how long a snapshot may be served without a
// successful rebuild. Refresh failure keeps the previous snapshot (that is
// what protects clients from a transient DB hiccup), but unbounded
// staleness would keep serving dead/revoked nodes forever with no client
// signal. 24h is twice the 12h stale flag in Status and one default
// Profile-Update-Interval: rebuilds tick hourly and retry with backoff, so
// a full day without one success is a broken pipeline, not a hiccup, and
// 503 preserves the client's last subscription instead (reaudit5 M3).
const snapshotMaxAge = 24 * time.Hour

// emptyPoolGrace bounds how long a never-non-empty pool stays unready
// after the first successful rebuild. Cold-start protection exists so a
// restart whose nodes aged out during downtime does not overwrite
// clients' last working subscription with an empty one before the
// checker has had a cycle to re-probe; the default checker cadence is
// 2h and rebuilds tick hourly, so 2h plus a second successful rebuild
// means the pool had its chance and is genuinely empty (fresh install,
// all sources removed). Serving the empty subscription then is the only
// exit from a permanent 503 (reaudit5 cross-review M3).
const emptyPoolGrace = 2 * time.Hour

// Readiness distinguishes why a snapshot may not be served, so the
// distribution handler can answer with a matching message and
// Retry-After instead of one opaque 503.
type Readiness int

const (
	// ReadinessReady: serve the snapshot (possibly a genuine empty pool).
	ReadinessReady Readiness = iota
	// ReadinessCold: no successful rebuild yet, or the last success is
	// older than snapshotMaxAge.
	ReadinessCold
	// ReadinessEmptyGrace: rebuilds succeed but no snapshot was ever
	// non-empty and the empty-pool grace period has not elapsed.
	ReadinessEmptyGrace
)

// Readiness reports the serving state and, for ReadinessEmptyGrace, how
// long until the grace period elapses.
func (c *AliveCache) Readiness() (Readiness, time.Duration) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.status.LastSuccess == nil || time.Since(*c.status.LastSuccess) > snapshotMaxAge {
		return ReadinessCold, 0
	}
	if c.everNonEmpty {
		return ReadinessReady, 0
	}
	if c.successes >= 2 && !c.firstSuccessAt.IsZero() {
		if elapsed := time.Since(c.firstSuccessAt); elapsed >= emptyPoolGrace {
			return ReadinessReady, 0
		} else {
			return ReadinessEmptyGrace, emptyPoolGrace - elapsed
		}
	}
	return ReadinessEmptyGrace, emptyPoolGrace
}

// Ready means a complete snapshot has been published and may be served:
// either some published snapshot was non-empty, or the empty-pool grace
// period elapsed with the pool still empty. The latest success must be
// within snapshotMaxAge either way; a later rebuild failure keeps the
// last successful snapshot available until that age cap.
func (c *AliveCache) Ready() bool {
	state, _ := c.Readiness()
	return state == ReadinessReady
}

// swap atomically replaces the entire tag cache map.
func (c *AliveCache) swap(tags map[string]*tagSubCache) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tags = tags
	if global := tags[""]; global != nil && len(global.entries) > 0 {
		c.everNonEmpty = true
	}
	now := time.Now().UTC()
	if c.firstSuccessAt.IsZero() {
		c.firstSuccessAt = now
	}
	c.successes++
	c.status.LastSuccess = &now
	c.status.Version++
	c.status.Failures = 0
}

// ForTag returns a snapshot of all alive entries for the given checker tag.
// tag=="" returns the global view (union of all tags, nodes.score as score).
// Returns nil if no cache data exists for the tag yet.
func (c *AliveCache) ForTag(tag string) []*NodeCacheEntry {
	c.mu.RLock()
	defer c.mu.RUnlock()
	sub, ok := c.tags[tag]
	if !ok {
		return nil
	}
	out := make([]*NodeCacheEntry, 0, len(sub.entries))
	for _, e := range sub.entries {
		out = append(out, cloneNodeCacheEntry(e))
	}
	return out
}

// cloneNodeCacheEntry copies an entry so callers can never mutate the
// shared snapshot (audit 5-1). Reference fields are deep-copied except
// ProxyNode, which is read-only by convention (generators copy its map
// via ClashMap before rendering).
func cloneNodeCacheEntry(e *NodeCacheEntry) *NodeCacheEntry {
	if e == nil {
		return nil
	}
	clone := *e
	if e.StreamingResult != nil {
		clone.StreamingResult = make(map[string]bool, len(e.StreamingResult))
		for k, v := range e.StreamingResult {
			clone.StreamingResult[k] = v
		}
	}
	clone.SourceIDs = append([]string(nil), e.SourceIDs...)
	return &clone
}

// All returns the global alive-node view. Backward-compat alias for ForTag("").
func (c *AliveCache) All() []*NodeCacheEntry {
	return c.ForTag("")
}

// AllTags returns the checker tags that have active sub-caches (excludes "").
func (c *AliveCache) AllTags() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]string, 0, len(c.tags))
	for t := range c.tags {
		if t != "" {
			out = append(out, t)
		}
	}
	return out
}

// ByRegion returns entries for a specific region from the global view.
func (c *AliveCache) ByRegion(region string) []*NodeCacheEntry {
	c.mu.RLock()
	defer c.mu.RUnlock()
	sub, ok := c.tags[""]
	if !ok {
		return nil
	}
	entries := sub.byRegion[region]
	out := make([]*NodeCacheEntry, 0, len(entries))
	for _, e := range entries {
		out = append(out, cloneNodeCacheEntry(e))
	}
	return out
}

// Regions returns all known region keys in the global view.
func (c *AliveCache) Regions() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	sub, ok := c.tags[""]
	if !ok {
		return nil
	}
	regions := make([]string, 0, len(sub.byRegion))
	for r := range sub.byRegion {
		regions = append(regions, r)
	}
	return regions
}

// Size returns the number of cached entries in the global view.
func (c *AliveCache) Size() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	sub, ok := c.tags[""]
	if !ok {
		return 0
	}
	return len(sub.entries)
}

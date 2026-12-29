// Package scoring implements the EWMA-based node scoring algorithm.
// It satisfies checker.ScoringPort and writes nodes.score to the DB.
package scoring

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/safe"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Normalisation reference constants.
//
// The latency/jitter anchors are configurable because the right anchor depends
// on how the checker measures: while every sample paid a fresh tunnel handshake
// the pool sat at 2.0-2.6s, so 3000ms was a sane anchor; once probes reuse a
// connection the same nodes read 300-500ms, and keeping 3000ms would put nearly
// everything at grade A.
//
// defaultSpeedAnchorKbps replaces a hard-coded 163840 (20.48 MB/s). Measured
// 2026-12-04 against 14 nodes with end-to-end throughput: at that anchor a
// 1.6 MB/s node earned only 0.28 on the speed term, so good nodes scored below
// the 0.70 distribution floor while a 37 KB/s node kept its latency-only 0.90.
// The anchor belongs where the pool actually lives, not an order of magnitude
// above it.
const (
	// defaultSpeedAnchorKbps is the throughput that saturates the multiplier,
	// on a LOG scale (see computeScore).
	//
	// A square-root or linear curve could not satisfy both ends at once. The pool
	// is p50 491 kbps, p75 2752, p90 20799 — a 40x spread — and with sqrt, an
	// anchor low enough to let the median node clear the 0.70 gate flattened
	// 1 MB/s and 600 KB/s into the same score, while a higher anchor pushed the
	// median under the gate. Log separates every band: 40 KB/s 0.580, p50 0.721,
	// 1 MB/s 0.760, 8 MB/s 0.877, saturated 0.954.
	defaultSpeedAnchorKbps float64 = 32000
	// defaultSpeedNeutralKbps is the throughput that maps to a 1.0 multiplier:
	// "average", neither rewarded nor punished.
	//
	// Raised from 500 (the pool median) to 1500 on 2026-12-06. The median was the
	// wrong anchor for a usable threshold: because the band is normalised so that
	// neutral sits at exactly 1.0, half the pool sat at or above the identity
	// point, and 741 kbps — about 90 KB/s, which cannot play video — scored a 1.027
	// multiplier, i.e. a reward. Measured on the live pool, 22 nodes under
	// 1.5 MB/s carried 0.70+ scores and took subscription slots from faster ones.
	//
	// At 1500 those same nodes drop to 0.952 while 8 MB/s keeps 1.113, so speed
	// finally separates them instead of shifting every node by the same amount.
	// The 400 kbps hard zero below is unchanged: that rule handles "unusable".
	defaultSpeedNeutralKbps float64 = 1500
	// The multiplier band. Below 1.0 slows a node down relative to its latency
	// profile; above 1.0 speeds it up. 0.45-1.15 puts a quality-0.83 node at the
	// pool median throughput just over the 0.70 gate (0.721) and the 320 kbps
	// tail just under it (0.697), which is the split the dispatcher needs.
	defaultSpeedMultMin float64 = 0.45
	defaultSpeedMultMax float64 = 1.15
	// Throughput below this is unusable for browsing, so the multiplier goes to
	// zero regardless of latency. 400 kbps is 50 KB/s — below the 491 kbps pool
	// median but well above the 40 KB/s tail that must never ship.
	// A rule, not a curve: see speedMultiplier.
	defaultSpeedUnusableKbps float64 = 400
	// Throughput below this earns an extra penalty multiplier on top of the band.
	// The band alone cannot express it: quality is a weighted sum of latency and
	// jitter, so a 4.4 Mbps node at 45 ms can outrank a 512 Mbps node at 120 ms.
	// Measured 2026-12-06 across 872 alive nodes — S (score>=0.85) held 169 nodes
	// whose throughput p50 was 10.2 Mbps and whose minimum was 0.5. With this gate
	// S falls to 101, p50 rises to 51.1 Mbps and the minimum to 8.5, with no other
	// parameter or grade threshold changed.
	//
	// 8000 kbps is deliberately the pool's "usable" line: a node at 1 MB/s must
	// keep clearing the 0.70 distribution floor (TestSpeedAnchorSeparatesUsable…
	// pins that), so the gate sits just below it. A higher gate demoted 1 MB/s
	// nodes below the floor and would have changed what the dispatcher ships.
	// A rule, not a curve: see speedMultiplier. 0 disables the gate.
	defaultSpeedGateKbps float64 = 8000
	// defaultSpeedGatePenalty multiplies the band when kbps < defaultSpeedGateKbps.
	defaultSpeedGatePenalty float64 = 0.75
	// defaultUnmeasuredScoreCap keeps a node with NO throughput reading out of the
	// top grade. "Not measured" is not "measured fast": on 2026-12-07 the pool held
	// 11 alive nodes graded S (score >= 0.85) that had never produced a single speed
	// reading, two of which were shipping in the subscription with no speed label.
	// They rank on latency and jitter alone, which is a legitimate ordering but not
	// evidence of a usable link. Capped just below the default S threshold (0.85);
	// they still ship (>= 0.70) and still outrank measured-slow nodes.
	// 0 disables the cap.
	defaultUnmeasuredScoreCap float64 = 0.84
)

// scoringSnapshot is one generation of the scoring tunables the package-level
// getters read. One atomic pointer swap publishes all of them together — the
// old per-field atomics could interleave a half-applied loadParams (P1-A).
type scoringSnapshot struct {
	SpeedAnchorKbps   float64
	SpeedNeutralKbps  float64
	SpeedMultMin      float64
	SpeedMultMax      float64
	SpeedUnusableKbps float64
	SpeedGateKbps     float64
	SpeedGatePenalty  float64
	UnmeasuredCap     float64
	JitterMedian      bool
}

var scoringSnap atomic.Pointer[scoringSnapshot]

// updateScoringSnapshot publishes a modified copy in one pointer swap.
func updateScoringSnapshot(fn func(*scoringSnapshot)) {
	for {
		old := scoringSnap.Load()
		nw := *old
		fn(&nw)
		if scoringSnap.CompareAndSwap(old, &nw) {
			return
		}
	}
}

func init() {
	scoringSnap.Store(&scoringSnapshot{
		SpeedAnchorKbps:   defaultSpeedAnchorKbps,
		SpeedNeutralKbps:  defaultSpeedNeutralKbps,
		SpeedMultMin:      defaultSpeedMultMin,
		SpeedMultMax:      defaultSpeedMultMax,
		SpeedUnusableKbps: defaultSpeedUnusableKbps,
		SpeedGateKbps:     defaultSpeedGateKbps,
		SpeedGatePenalty:  defaultSpeedGatePenalty,
		UnmeasuredCap:     defaultUnmeasuredScoreCap,
		// Median matches the seeded default for score_jitter_aggregate.
		JitterMedian: true,
	})
}

// medianFloat returns the median of xs (mean of the two middle values for even
// length). Empty input yields 0.
func medianFloat(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := append([]float64(nil), xs...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// The snapshot accessors apply the same >0 fallback-to-default rule the old
// package-level getters had, but read one captured generation: a scorer that
// loads the snapshot once can never mix two config generations mid-computation
// (audit 4-2).
func (snap *scoringSnapshot) anchor() float64 {
	if v := snap.SpeedAnchorKbps; v > 0 {
		return v
	}
	return defaultSpeedAnchorKbps
}

func (snap *scoringSnapshot) neutral() float64 {
	if v := snap.SpeedNeutralKbps; v > 0 {
		return v
	}
	return defaultSpeedNeutralKbps
}

// multMin honors an explicit zero (config contract allows 0); only a
// negative dirty value falls back to the default.
func (snap *scoringSnapshot) multMin() float64 {
	if snap.SpeedMultMin < 0 {
		return defaultSpeedMultMin
	}
	return snap.SpeedMultMin
}

func (snap *scoringSnapshot) multMax() float64 {
	if snap.SpeedMultMax < 0 {
		return defaultSpeedMultMax
	}
	return snap.SpeedMultMax
}

// unusable is the reading below which a node scores as unusable regardless of
// its latency. See speedMultiplier.
// unusable honors an explicit zero: 0 disables the unusable line.
func (snap *scoringSnapshot) unusable() float64 {
	if snap.SpeedUnusableKbps < 0 {
		return defaultSpeedUnusableKbps
	}
	return snap.SpeedUnusableKbps
}

// scoreLatencyCurve computes the logarithmic latency score. Log1p keeps
// precision for very small k, where 1+k rounds to 1 and Log(1+k)=0 would
// turn the ratio into NaN.
func scoreLatencyCurve(k, latencyX float64) float64 {
	if k <= 0 {
		k = 0.3
	}
	return 1.0 - math.Log1p(k*latencyX)/math.Log1p(k)
}

// gate is the throughput below which the gate penalty applies. Zero disables
// the gate, which is also the rollback switch.
func (snap *scoringSnapshot) gate() float64 {
	return snap.SpeedGateKbps
}

// gatePenalty is the multiplier applied under the gate.
func (snap *scoringSnapshot) gatePenalty() float64 {
	if v := snap.SpeedGatePenalty; v > 0 {
		return v
	}
	return defaultSpeedGatePenalty
}

// unmeasuredCap is the ceiling applied to a node whose speed reading is
// absent. Zero means the cap is off.
func (snap *scoringSnapshot) unmeasuredCap() float64 {
	return snap.UnmeasuredCap
}

// defaultSpeedEvidenceMaxAge is the floor for the speed-evidence window:
// how old the newest speed reading may be, relative to the newest latency
// record, before it stops counting as evidence. Speed is measured once per
// check_speed_refresh_hours while latency is checked every cycle, so the
// window derives from that period (see speedEvidenceMaxAgeFor); beyond it
// the node returns to the unmeasured path instead of being pinned forever
// by an ancient reading (audit 4-4, cross-review M4).
const defaultSpeedEvidenceMaxAge = 7 * 24 * time.Hour

// speedEvidenceMaxAgeFor derives the evidence window from the configured
// speed refresh period: max(2*refresh, 7d), matching the cache-side speed
// cutoff (2*check_speed_refresh_hours). refresh<=0 means speed is measured
// every round, so the 7d floor applies. A fixed 7d window silently expired
// every reading once an operator raised the refresh period past a week.
func speedEvidenceMaxAgeFor(refreshHours float64) time.Duration {
	if !(refreshHours > 0) {
		return defaultSpeedEvidenceMaxAge
	}
	// Cap before converting so an absurd config value cannot overflow
	// time.Duration into a negative window.
	const maxRefreshHours = 24 * 365 * 5
	if refreshHours > maxRefreshHours {
		refreshHours = maxRefreshHours
	}
	refreshWindow := time.Duration(2 * refreshHours * float64(time.Hour))
	if refreshWindow < defaultSpeedEvidenceMaxAge {
		return defaultSpeedEvidenceMaxAge
	}
	return refreshWindow
}

// defaultLatencyAnchorMs / defaultJitterAnchorMs are used when the config table
// has no override. Chosen from the measured warm-connection distribution
// (median ~350ms, good <=500ms, dead-by-1.2s).
const (
	defaultLatencyAnchorMs float64 = 1500
	defaultJitterAnchorMs  float64 = 400
)

// Normalisation curves. "log" is the historical curve; "exp" decays
// asymptotically so no sample saturates. See computeScore for the measurement
// that motivated the alternative.
const (
	curveLog = "log"
	curveExp = "exp"
)

// Service implements checker.ScoringPort.
type Service struct {
	db *gorm.DB

	mu                      sync.RWMutex
	refreshMu               sync.Mutex
	refreshRetryHookMu      sync.RWMutex
	refreshRetrySuccessHook func(context.Context)
	refreshGeneration       atomic.Uint64
	// nodeMu guards nodeLocks. Two tag rows of the SAME node must not interleave
	// (each upsert is followed by an AVG over that node's tags), but different
	// nodes share nothing. The previous single mutex serialised the whole pool,
	// so a config-triggered rescore blocked every checker submission behind it.
	nodeMu         sync.Mutex
	nodeLocks      map[uuid.UUID]*nodeLockEntry
	params         scoreParams
	paramsExpireAt time.Time
	// paramsGeneration bumps on every params-cache publish/invalidation so a
	// slow loadParams that read older settings cannot overwrite a newer cache
	// entry when it finally stores (audit R11/A2), mirroring aggGeneration;
	// guarded by mu.
	paramsGeneration uint64
	// aggParams/aggExpireAt mirror the grade subset of params for
	// RecomputeNodeAggregates, sharing loadParams' TTL and invalidation
	// (F1-12); guarded by mu.
	aggParams   scoreParams
	aggExpireAt time.Time
	// aggGeneration bumps on every agg-cache publish/invalidation so a
	// slow aggregate load that read older settings cannot overwrite a
	// newer cache entry when it finally stores.
	aggGeneration uint64
	// pendingChanged carries changed keys from an unsuccessful refresh to the
	// next generation (P1-A); guarded by refreshMu.
	pendingChanged map[string]struct{}
	// A failed refresh that leaves pendingChanged must retry on its own
	// instead of waiting for the next config change (audit R11/A1).
	// retryTimer/retrySeq/retryBackoff are guarded by refreshMu;
	// retryBackoffBase is a test seam (zero means defaultRefreshRetryBase).
	retryTimer       *time.Timer
	retrySeq         uint64
	retryBackoff     time.Duration
	retryBackoffBase time.Duration
	retryAttempts    int
}

// SetRefreshRetrySuccessHook sets the callback invoked after a background
// config-change rescore retry succeeds.
func (s *Service) SetRefreshRetrySuccessHook(hook func(context.Context)) {
	s.refreshRetryHookMu.Lock()
	s.refreshRetrySuccessHook = hook
	s.refreshRetryHookMu.Unlock()
}

// Refresh-retry backoff (audit R11/A1): a failed config-change rescore retains
// pendingChanged, and re-arming a timer is what eventually drains it.
const (
	defaultRefreshRetryBase = 30 * time.Second
	refreshRetryMax         = 5 * time.Minute
	// Generous because a full rescore of a large pool can take minutes; the
	// timeout only bounds a hung DB, it is not a per-node budget.
	refreshRetryTimeout = 10 * time.Minute
	// Cap consecutive background retries (cross-review R11): a
	// deterministic failure (e.g. a data-triggered panic, now converted
	// to an error by recoverRefreshPanic) must not rescore the whole
	// pool every backoff interval forever. pendingChanged is retained,
	// so the next external config change still merges and retries it.
	refreshRetryMaxAttempts = 20
)

// scoreParams mirrors the configurable scoring tunables.
//
// historySince cuts off deep-check records older than the given instant. It
// exists because a change in HOW the checker measures makes old records
// incomparable: until 2026-11-17 every sample paid a fresh tunnel handshake,
// so the pool sat at 2.0-2.6s; afterwards the same nodes read 0.3-0.5s. Mixing
// the two would drag every score down for many cycles. Empty means no cutoff.
type scoreParams struct {
	// snap is the scoringSnapshot generation published with these
	// params. Scorers must use it rather than re-loading the global:
	// params read from the cache and a snapshot published by a
	// concurrent refresh are different generations, and mixing them
	// stored scores (and fingerprints) no single config produced.
	snap                *scoringSnapshot
	historySince        time.Time
	speedEvidenceMaxAge time.Duration
	alpha               float64
	wLatency            float64
	wStability          float64
	wSpeed              float64
	speedAnchorKbps     float64
	speedNeutralKbps    float64
	speedMultMin        float64
	speedMultMax        float64
	speedUnusableKbps   float64
	speedGateKbps       float64
	speedGatePenalty    float64
	unmeasuredCap       float64
	latencyCurveK       float64
	jitterThresholdMs   float64
	latencyAnchorMs     float64
	jitterAnchorMs      float64
	curve               string
	jitterWeight        float64
	failCostMs          float64
	gradeSMin           float64
	gradeAMin           float64
	gradeBMin           float64
	gradeCMin           float64
}

var aggregateParamKeys = []string{
	"grade_s_min",
	"grade_a_min",
	"grade_b_min",
	"grade_c_min",
	"grade_jitter_weight",
	"grade_fail_cost_ms",
}

const scoreParamsTTL = time.Minute

// NewService creates a scoring Service.
func NewService(db *gorm.DB) *Service {
	return &Service{db: db}
}

// ComputeAndUpdateScore recalculates the EWMA score for nodeID using the
// "default" checker tag. It satisfies checker.ScoringPort.
func (s *Service) ComputeAndUpdateScore(ctx context.Context, nodeID uuid.UUID) error {
	return s.ComputeAndUpdateTagScore(ctx, nodeID, "default")
}

// RecomputeZeroScores repairs nodes whose score collapsed to 0 while they do
// have deep-check history, and backfills the experience grade for nodes that
// predate it. Runs once at startup: a cutoff, measurement or grading change must
// not leave nodes unscored/unlabelled and thereby unranked.
func (s *Service) RecomputeZeroScores(ctx context.Context) (int, error) {
	type row struct {
		NodeID     uuid.UUID `gorm:"column:node_id"`
		CheckerTag string    `gorm:"column:checker_tag"`
	}
	var rows []row
	// Recompute only real checker tags recorded for this node. A synthetic
	// "local" tag would pollute node_tag_scores and could skew the global AVG.
	query := `
SELECT DISTINCT d.node_id, d.checker_tag
FROM node_deep_checks d
JOIN nodes n ON n.id = d.node_id
WHERE n.archived_at IS NULL AND n.alive AND (n.score <= 0 OR n.grade = '')
  AND d.source = 'direct'`
	if RescoreAllOnStart() {
		// Widened: every alive node that has history. Needed when the scoring
		// FORMULA changes, because a stored score is only rewritten for the nodes
		// the checker deep-checks that cycle — without this, old and new scores
		// would mix for days while the checker works through the pool, and the
		// ranking would be a blend of two formulas. Reads only stored check/score rows:
		// no network, no Worker quota.
		query = `
SELECT DISTINCT d.node_id, d.checker_tag
FROM node_deep_checks d
JOIN nodes n ON n.id = d.node_id
WHERE n.archived_at IS NULL AND n.alive AND d.source = 'direct'
UNION
SELECT DISTINCT s.node_id, s.checker_tag
FROM node_tag_scores s
JOIN nodes n ON n.id = s.node_id
WHERE n.archived_at IS NULL AND n.alive`
	}
	err := s.db.WithContext(ctx).Raw(query).Scan(&rows).Error
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range rows {
		if err := s.ComputeAndUpdateTagScore(ctx, r.NodeID, r.CheckerTag); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// RescoreAllOnStart reports whether a startup rescore should cover every alive
// node with deep-check history rather than only the unscored ones. Set
// RESCORE_ALL_ON_START=1 for one start after changing the scoring formula; leave
// it unset otherwise so ordinary restarts stay cheap.
func RescoreAllOnStart() bool {
	v := strings.TrimSpace(os.Getenv("RESCORE_ALL_ON_START"))
	return v == "1" || strings.EqualFold(v, "true")
}

// RecomputeUnmeasuredCappedScores repairs stored scores above the active
// unmeasured ceiling when the node has no positive direct speed reading.
// Each node is recalculated under its actual checker tags.
func (s *Service) RecomputeUnmeasuredCappedScores(ctx context.Context) (int, error) {
	// Refresh the DB-backed setting before deciding whether any rows need repair.
	params, err := s.loadParams(ctx)
	if err != nil {
		return 0, err
	}
	cap := params.unmeasuredCap
	if cap <= 0 {
		return 0, nil
	}
	type row struct {
		NodeID     uuid.UUID `gorm:"column:node_id"`
		CheckerTag string    `gorm:"column:checker_tag"`
	}
	var rows []row
	// Select by per-tag score: a node average can hide a violating tag
	// (audit B2-M3). Row presence marks direct evidence; recomputing an
	// evidence-bearing tag is idempotent, so no speed filter is needed.
	err = s.db.WithContext(ctx).Raw("SELECT s.node_id, s.checker_tag FROM node_tag_scores s JOIN nodes n ON n.id = s.node_id WHERE n.archived_at IS NULL AND n.alive AND s.score > ?", cap).Scan(&rows).Error
	if err != nil {
		return 0, err
	}
	updated := 0
	var errs []error
	for _, r := range rows {
		// One bad row must not strand the rest above the cap until the
		// next startup (this runs only from the startup path).
		if err := s.ComputeAndUpdateTagScore(ctx, r.NodeID, r.CheckerTag); err != nil {
			errs = append(errs, err)
			continue
		}
		updated++
	}
	return updated, errors.Join(errs...)
}

// scoreAffectingKeys are the config keys whose change invalidates a stored
// score or grade. It mirrors what loadParams consumes; a key that is missing
// here would be editable in the panel while having no effect on existing rows.
// score_weight_speed is deliberately absent: computeScore stopped reading it
// when speed became a multiplier, and leaving it in would trigger a full pass
// for a setting that does nothing.
var scoreAffectingKeys = map[string]struct{}{
	"score_decay_alpha":                {},
	"score_weight_latency":             {},
	"score_weight_stability":           {},
	"score_speed_anchor_kbps":          {},
	"score_speed_neutral_kbps":         {},
	"score_speed_mult_min":             {},
	"score_speed_mult_max":             {},
	"score_speed_unusable_kbps":        {},
	"score_speed_gate_kbps":            {},
	"score_speed_gate_penalty":         {},
	"score_unmeasured_max":             {},
	"score_latency_curve_k":            {},
	"score_jitter_linear_threshold_ms": {},
	"score_max_latency_ms":             {},
	"score_max_jitter_ms":              {},
	"score_history_since":              {},
	"score_curve":                      {},
	"score_jitter_aggregate":           {},
	"grade_jitter_weight":              {},
	"grade_fail_cost_ms":               {},
	"grade_s_min":                      {},
	"grade_a_min":                      {},
	"grade_b_min":                      {},
	"grade_c_min":                      {},
	// The evidence window derives from the speed refresh period, so
	// changing it changes scores (cross-review M4).
	"check_speed_refresh_hours": {},
}

// AffectsStoredScores reports whether any changed key feeds the score or grade.
func AffectsStoredScores(changed map[string]struct{}) bool {
	for key := range changed {
		if _, ok := scoreAffectingKeys[key]; ok {
			return true
		}
	}
	return false
}

// RefreshAfterConfigChange invalidates cached scoring parameters and recomputes
// existing scores when a scoring threshold changes. It only reads stored direct
// checks; no network probe or synthetic checker tag is created.
func (s *Service) RefreshAfterConfigChange(ctx context.Context, changed map[string]struct{}) (int, error) {
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	// Allocate the generation inside the lock: refreshes then run in the
	// order they acquire refreshMu, so no request can be superseded before
	// it runs and strand its changed set in pendingChanged with no consumer.
	generation := s.refreshGeneration.Add(1)
	// Merge any change sets retained from unsuccessful generations.
	if len(s.pendingChanged) > 0 {
		merged := make(map[string]struct{}, len(changed)+len(s.pendingChanged))
		for k := range changed {
			merged[k] = struct{}{}
		}
		for k := range s.pendingChanged {
			merged[k] = struct{}{}
		}
		changed = merged
		s.pendingChanged = nil
	}

	// Restore the full change set on every unsuccessful run. A partial rescore
	// may have updated some rows, but repeating those rows is safe and keeps
	// failed rows from being lost without tracking per-row retry state.
	completed := false
	// Registered after the refreshMu unlock defer, so it runs BEFORE the
	// unlock and can safely arm/cancel the retry timer under refreshMu
	// (audit R11/A1).
	defer func() {
		if !completed {
			s.recordPendingChanged(changed)
			s.armRefreshRetryLocked()
		} else {
			s.cancelRefreshRetryLocked()
		}
	}()

	// Recompute whenever a setting that feeds the stored score or the grade
	// changes. The earlier version only accepted three keys and documented the
	// rest as "do not change the stored score", which was untrue for the
	// formula's own inputs: editing score_max_latency_ms, score_curve or
	// score_decay_alpha in the panel left every row ranked by the old formula
	// until someone set RESCORE_ALL_ON_START, and nothing in the UI said so.
	if !AffectsStoredScores(changed) {
		// Nothing to recompute is a successful run: without this the defer
		// above re-seeds the merged set forever and pendingChanged never
		// drains for non-score keys.
		completed = true
		return 0, nil
	}

	s.mu.Lock()
	s.paramsExpireAt = time.Time{}
	s.aggExpireAt = time.Time{}
	s.aggGeneration++
	s.paramsGeneration++ // audit R11/A2: invalidate any in-flight params load
	s.mu.Unlock()
	if _, err := s.loadParams(ctx); err != nil {
		return 0, err
	}

	// Union the stored score tags: a tag whose direct history was cleaned
	// up never reappears from node_deep_checks, so without the union its
	// stale score would feed the cross-tag AVG forever (audit 4-2).
	// Recomputing such a tag finds no records and deletes its row.
	query := `SELECT DISTINCT d.node_id, d.checker_tag
FROM node_deep_checks d
JOIN nodes n ON n.id = d.node_id
WHERE n.archived_at IS NULL AND n.alive AND d.source = 'direct'
UNION
SELECT DISTINCT s.node_id, s.checker_tag
FROM node_tag_scores s
JOIN nodes n ON n.id = s.node_id
WHERE n.archived_at IS NULL AND n.alive`
	// No narrow query for a score_unmeasured_max-only change: the cap applies
	// per tag, but the old NOT EXISTS filter was per node, so a node whose
	// other tag had a speed reading kept its unmeasured tag at the stale cap
	// forever (audit 4-5). A full rescore is the reliable set.
	var rows []struct {
		NodeID     uuid.UUID `gorm:"column:node_id"`
		CheckerTag string    `gorm:"column:checker_tag"`
	}
	if err := s.db.WithContext(ctx).Raw(query).Scan(&rows).Error; err != nil {
		return 0, err
	}
	// Rescore with a bounded worker pool. Different nodes are independent (see
	// lockNode), and one pass over the alive pool is thousands of nodes — done
	// serially it held the process for minutes, and with the old single mutex it
	// also stalled every checker submission queued behind it.
	const refreshWorkers = 4
	var (
		wg       sync.WaitGroup
		countMu  sync.Mutex
		updated  int
		firstErr error
	)
	sem := make(chan struct{}, refreshWorkers)
dispatch:
	for _, row := range rows {
		if ctx.Err() != nil {
			break
		}
		if generation != s.refreshGeneration.Load() {
			break
		}
		row := row
		// Listen for cancellation while blocked on a full semaphore:
		// a plain send only rechecked ctx after a worker finished, so
		// a cancelled refresh waited out one more worker round.
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			break dispatch
		}
		wg.Add(1)
		safe.Go("scoring-refresh-worker", func() {
			defer wg.Done()
			defer func() { <-sem }()
			// Recover inside the worker so a panic becomes firstErr instead
			// of being swallowed by safe.Go after the refresh already
			// reported success (audit R11/A5).
			err := recoverRefreshPanic(func() error {
				return s.ComputeAndUpdateTagScore(ctx, row.NodeID, row.CheckerTag)
			})
			countMu.Lock()
			defer countMu.Unlock()
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				return
			}
			updated++
		})
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return updated, err
	}
	if generation != s.refreshGeneration.Load() {
		return updated, context.Canceled
	}
	if firstErr != nil {
		return updated, firstErr
	}
	completed = true
	return updated, nil
}

// recordPendingChanged merges changed into pendingChanged; caller holds refreshMu.
func (s *Service) recordPendingChanged(changed map[string]struct{}) {
	if len(changed) == 0 {
		return
	}
	if s.pendingChanged == nil {
		s.pendingChanged = make(map[string]struct{}, len(changed))
	}
	for k := range changed {
		s.pendingChanged[k] = struct{}{}
	}
}

// armRefreshRetryLocked schedules a background retry of
// RefreshAfterConfigChange when a run fails and leaves pendingChanged with no
// consumer (audit R11/A1). Caller holds refreshMu. Only one timer is kept
// armed; a later failure while a retry is pending merges into that retry's
// pendingChanged instead of stacking a second timer. The delay backs off from
// the base to the cap.
func (s *Service) armRefreshRetryLocked() {
	if len(s.pendingChanged) == 0 || s.retryTimer != nil {
		return
	}
	if s.retryAttempts >= refreshRetryMaxAttempts {
		log.Error().Int("attempts", s.retryAttempts).
			Msg("scoring: config-change rescore retry cap reached; pending changes retained for next config change")
		return
	}
	s.retryAttempts++
	base := s.retryBackoffBase
	if base <= 0 {
		base = defaultRefreshRetryBase
	}
	delay := s.retryBackoff
	if delay <= 0 {
		delay = base
	}
	if delay > refreshRetryMax {
		delay = refreshRetryMax
	}
	s.retryBackoff = delay * 2
	if s.retryBackoff > refreshRetryMax {
		s.retryBackoff = refreshRetryMax
	}
	// A seq token lets cancelRefreshRetryLocked invalidate a callback that
	// time.Timer.Stop could not prevent from running.
	s.retrySeq++
	seq := s.retrySeq
	s.retryTimer = time.AfterFunc(delay, func() {
		// safe.Call: the timer goroutine is outside every worker recover;
		// a panic in the retry body must not crash the process, and the
		// refresh defer re-arms pendingChanged on the way out (reaudit5 M1).
		safe.Call("scoring-refresh-retry", func() {
			s.refreshMu.Lock()
			if s.retrySeq != seq {
				s.refreshMu.Unlock()
				return
			}
			// Clear our slot before running so a failed retry can re-arm.
			s.retryTimer = nil
			s.refreshMu.Unlock()

			ctx, cancel := context.WithTimeout(context.Background(), refreshRetryTimeout)
			defer cancel()
			// nil changed merges pendingChanged; a failure re-arms via the defer
			// in RefreshAfterConfigChange, a success cancels and resets backoff.
			if _, err := s.RefreshAfterConfigChange(ctx, nil); err != nil {
				log.Warn().Err(err).Msg("scoring: config-change rescore retry failed; will retry with backoff")
			} else {
				s.refreshRetryHookMu.RLock()
				hook := s.refreshRetrySuccessHook
				s.refreshRetryHookMu.RUnlock()
				if hook != nil {
					hook(ctx)
				}
			}
		})
	})
}

// cancelRefreshRetryLocked stops a pending retry and resets the backoff after
// a successful refresh (audit R11/A1). Caller holds refreshMu.
func (s *Service) cancelRefreshRetryLocked() {
	if s.retryTimer != nil {
		s.retryTimer.Stop()
		s.retryTimer = nil
	}
	// Invalidate any callback Stop could not prevent from running.
	s.retrySeq++
	s.retryBackoff = 0
	s.retryAttempts = 0
}

// recoverRefreshPanic runs fn and converts any panic into an error. The
// refresh worker previously relied on safe.Go to recover panics, which
// happened after the worker returned, so RefreshAfterConfigChange reported
// success despite a crashed rescore (audit R11/A5). Kept as a free function
// so the panic path is testable without a live DB.
func recoverRefreshPanic(fn func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("scoring refresh worker panic: %v", r)
		}
	}()
	return fn()
}

// clampAnchorMs converts a configurable anchor (ms) to an int, clamping to
// [1, 600000]. The previous int(x) cast truncated fractional configs and
// overflowed to an implementation-defined value for huge floats, turning a
// missing sample (-1) into a nonsense latency (audit R11/A6). NaN maps to the
// floor, +Inf to the ceiling.
func clampAnchorMs(v float64) int {
	const (
		minAnchorMs = 1
		maxAnchorMs = 600000
	)
	if math.IsNaN(v) || v < minAnchorMs {
		return minAnchorMs
	}
	if v > maxAnchorMs {
		return maxAnchorMs
	}
	return int(v)
}

// nodeLockEntry is one node's mutex plus the number of goroutines holding
// or waiting on it. The entry is dropped when the count reaches zero, so
// the map tracks nodes being scored now, not every node ever scored
// (reaudit5 concurrency L8; same shape as sourcelock).
type nodeLockEntry struct {
	mu   sync.Mutex
	refs int
}

// lockNode serialises scoring of one node; the returned func releases it.
//
// The only ordering that matters is between the tag rows of the same node: each
// tag upsert is followed by an AVG over that node's tags, so interleaving them
// could leave the AVG computed from a stale set. Nodes are independent, which is
// what makes a parallel rescore safe.
func (s *Service) lockNode(id uuid.UUID) func() {
	s.nodeMu.Lock()
	if s.nodeLocks == nil {
		s.nodeLocks = make(map[uuid.UUID]*nodeLockEntry)
	}
	e := s.nodeLocks[id]
	if e == nil {
		e = &nodeLockEntry{}
		s.nodeLocks[id] = e
	}
	// Count waiters before blocking: an entry with refs > 0 is never
	// reclaimed, so a waiter can never end up on a different mutex than
	// the holder it queued behind.
	e.refs++
	s.nodeMu.Unlock()

	e.mu.Lock()
	var once sync.Once
	return func() {
		once.Do(func() {
			e.mu.Unlock()
			s.nodeMu.Lock()
			e.refs--
			if e.refs == 0 {
				delete(s.nodeLocks, id)
			}
			s.nodeMu.Unlock()
		})
	}
}

// ComputeAndUpdateTagScore computes the EWMA score for a specific checker tag,
// UPSERTs node_tag_scores, then updates nodes.score with the AVG across all
// tags that have at least one deep check recorded.
func (s *Service) ComputeAndUpdateTagScore(ctx context.Context, nodeID uuid.UUID, checkerTag string) error {
	unlock := s.lockNode(nodeID)
	defer unlock()
	return s.computeAndUpdateTagScore(ctx, nodeID, checkerTag)
}

func (s *Service) computeAndUpdateTagScore(ctx context.Context, nodeID uuid.UUID, checkerTag string) error {
	params, err := s.loadParams(ctx)
	if err != nil {
		return err
	}
	// One snapshot generation for the whole computation and its
	// fingerprint: the snapshot published with these params, not a
	// fresh global load a concurrent refresh may have advanced past
	// the cached params (audit 4-2).
	snap := params.snapshot()

	records, err := s.loadDirectRecords(ctx, nodeID, checkerTag, params.historySince)
	if err != nil {
		return err
	}
	var newestRecordAt time.Time
	if len(records) > 0 {
		newestRecordAt = records[0].CheckedAt
	}
	speed, err := s.loadSpeedEvidence(ctx, nodeID, checkerTag, params.historySince, newestRecordAt, params.speedEvidenceMaxAge)
	if err != nil {
		return err
	}

	tagScore := computeScore(
		records,
		params.alpha,
		params.wLatency,
		params.wStability,
		params.wSpeed,
		params.latencyCurveK,
		params.jitterThresholdMs,
		params.latencyAnchorMs,
		params.jitterAnchorMs,
		params.curve,
		snap,
		speed,
	)

	// Persist the tag verdict and the node aggregate as one decision: a
	// failure between them used to leave a fresh tag row beside a stale node
	// score that ExplainNode then reported as current (audit 4-6).
	//
	// Row presence IS the evidence marker (audit 4-3): a tag with records
	// keeps a row even when its score is a measured zero (speed below the
	// unusable floor), and the AVG counts it; a tag with no direct records
	// at all has no row, so "no evidence" never masquerades as a zero.
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Lock the node row first: lockNode serializes this process only,
		// and under READ COMMITTED two instances computing different tags
		// for one node would each average without seeing the other's
		// uncommitted upsert, leaving a stale avg from the last writer
		// (cross-review P2-3). A missing row fails the transaction rather
		// than writing a tag score for a deleted node.
		lock := tx
		if tx.Dialector.Name() == "postgres" {
			lock = lock.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		var nodeRow model.Node
		if err := lock.Select("id").Where("id = ?", nodeID).First(&nodeRow).Error; err != nil {
			return err
		}

		if len(records) == 0 {
			if err := tx.Where("node_id = ? AND checker_tag = ?", nodeID, checkerTag).
				Delete(&model.NodeTagScore{}).Error; err != nil {
				return err
			}
		} else {
			upsert := model.NodeTagScore{
				NodeID:            nodeID,
				CheckerTag:        checkerTag,
				Score:             tagScore,
				ParamsFingerprint: paramsFingerprint(params, snap),
				UpdatedAt:         time.Now(),
			}
			if err := tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "node_id"}, {Name: "checker_tag"}},
				DoUpdates: clause.AssignmentColumns([]string{"score", "updated_at", "params_fingerprint"}),
			}).Create(&upsert).Error; err != nil {
				return err
			}
		}

		return recomputeNodeAggregate(tx, nodeID, params)
	})
}

// finiteOrZero keeps a non-finite intermediate from reaching int
// conversions or persisted display fields.
func finiteOrZero(f float64) float64 {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return f
}

// clampEffLatency bounds an effective latency before it is persisted via
// int(eff). finiteOrZero alone does not stop a finite-but-huge penalty
// (grade_fail_cost_ms / grade_jitter_weight accept any finite non-negative
// config value, e.g. 1e19) from overflowing the float→int conversion into
// a negative eff_latency_ms, which downstream reads as the <= 0 "unknown"
// sentinel instead of "penalized, rank last" (R15 D-01). The MaxInt32 cap
// also fits 32-bit DB columns; non-positive values keep the 0 sentinel.
func clampEffLatency(f float64) float64 {
	if math.IsInf(f, 1) {
		return float64(math.MaxInt32)
	}
	f = finiteOrZero(f)
	if f <= 0 {
		return 0
	}
	if f > float64(math.MaxInt32) {
		return float64(math.MaxInt32)
	}
	return f
}

// recomputeNodeAggregate writes the materialized node aggregate from all
// evidence-bearing tag scores and the newest direct observation.
//
// Keeping this query sequence shared is required by C-L14: pruning and normal
// scoring must use exactly the same AVG, effective-latency, and grade rules.
func recomputeNodeAggregate(tx *gorm.DB, nodeID uuid.UUID, params scoreParams) error {
	// Recompute nodes.score = AVG of every evidence-bearing tag score.
	var avg float64
	if err := tx.
		Model(&model.NodeTagScore{}).
		Select("COALESCE(AVG(score), 0)").
		Where("node_id = ?", nodeID).
		Scan(&avg).Error; err != nil {
		return err
	}

	// Effective latency stays a display figure; the band now comes from the score
	// so a node cannot be labelled D while its quality number says A.
	// It is derived from the node's newest direct observation across
	// tags, not from whichever tag recomputed last: refresh workers
	// finish in nondeterministic order, and the field breaks score
	// ties in distribution (audit 4-3).
	var eff float64
	var latest model.NodeDeepCheck
	if err := tx.
		Where("node_id = ? AND source = ?", nodeID, "direct").
		Order("checked_at DESC, checker_tag ASC, id DESC").
		Limit(1).
		Find(&latest).Error; err != nil {
		return err
	}
	if !latest.CheckedAt.IsZero() {
		ok, tot := parsePingMeta(latest.Metadata)
		eff = effLatency(latest.AvgLatencyMs, latest.JitterMs, ok, tot, params.jitterWeight, params.failCostMs)
	}
	// Clamp once so both persistence paths below write a valid latency.
	eff = clampEffLatency(eff)
	grade := gradeForScore(avg, params.gradeSMin, params.gradeAMin, params.gradeBMin, params.gradeCMin)

	// Never persist a non-finite score: a NaN would poison ordering and
	// aggregates downstream. Keep the previous stored score instead.
	if math.IsNaN(avg) || math.IsInf(avg, 0) {
		log.Warn().Str("node", nodeID.String()).Float64("avg", avg).Msg("scoring: non-finite aggregate score; keeping previous score")
		return tx.
			Model(&model.Node{}).
			Where("id = ?", nodeID).
			Updates(map[string]any{"eff_latency_ms": int(eff)}).Error
	}

	return tx.
		Model(&model.Node{}).
		Where("id = ?", nodeID).
		Updates(map[string]any{"score": avg, "eff_latency_ms": int(eff), "grade": grade}).Error
}

// snapshot returns the snapshot generation bundled with these params,
// falling back to the global for params constructed outside loadParams
// (aggregate loads and tests), which carry no speed-band generation.
func (p scoreParams) snapshot() *scoringSnapshot {
	if p.snap != nil {
		return p.snap
	}
	return scoringSnap.Load()
}

// loadAggregateParamsCached serves the grade parameters RecomputeNodeAggregates
// needs through the same TTL cache as loadParams (F1-12): the previous
// package-level loader read configs on every prune batch and could
// disagree with the scoring path's thresholds for up to a minute after
// a config change. A cold cache still reads through the caller's
// transaction, preserving C-L14 (a settings-read failure rolls back
// the prune).
func (s *Service) loadAggregateParamsCached(ctx context.Context, tx *gorm.DB) (scoreParams, error) {
	s.mu.RLock()
	if time.Now().Before(s.aggExpireAt) {
		params := s.aggParams
		s.mu.RUnlock()
		return params, nil
	}
	generation := s.aggGeneration
	s.mu.RUnlock()
	params, err := loadAggregateParams(ctx, tx)
	if err != nil {
		return scoreParams{}, err
	}
	return s.storeAggParams(generation, params), nil
}

// storeAggParams publishes an aggregate load only if no newer publish
// or invalidation landed while it was reading (possibly through an
// older transaction snapshot): storing then would overwrite the new
// cache with old settings for a fresh TTL. The newer entry is served
// when it is fresh; otherwise the loaded params are returned unstored.
func (s *Service) storeAggParams(generation uint64, params scoreParams) scoreParams {
	s.mu.Lock()
	defer s.mu.Unlock()
	if generation != s.aggGeneration {
		if time.Now().Before(s.aggExpireAt) {
			return s.aggParams
		}
		return params
	}
	s.aggParams = params
	s.aggExpireAt = time.Now().Add(scoreParamsTTL)
	s.aggGeneration++
	return params
}

// RecomputeNodeAggregates recomputes materialized aggregates for the supplied
// nodes using the transaction supplied by the caller.
//
// Cleanup calls this after locking nodes and deleting orphan evidence. Loading
// the grade parameters through the same transaction on a cold cache makes a
// settings-read failure roll back the prune instead of leaving nodes with
// stale scores (C-L14). Warm loads use the shared TTL cache and
// config-change invalidation instead of reading settings on every prune
// batch (F1-12).
func (s *Service) RecomputeNodeAggregates(ctx context.Context, tx *gorm.DB, nodeIDs []uuid.UUID) error {
	if len(nodeIDs) == 0 {
		return nil
	}
	params, err := s.loadAggregateParamsCached(ctx, tx)
	if err != nil {
		return err
	}
	for _, nodeID := range nodeIDs {
		if err := recomputeNodeAggregate(tx, nodeID, params); err != nil {
			return err
		}
	}
	return nil
}

func loadAggregateParams(ctx context.Context, tx *gorm.DB) (scoreParams, error) {
	params := scoreParams{
		jitterWeight: defaultJitterWeight,
		failCostMs:   defaultFailCostMs,
		gradeSMin:    defaultGradeSMin,
		gradeAMin:    defaultGradeAMin,
		gradeBMin:    defaultGradeBMin,
		gradeCMin:    defaultGradeCMin,
	}
	var rows []model.Config
	if err := tx.WithContext(ctx).
		Where("key IN ?", aggregateParamKeys).
		Find(&rows).Error; err != nil {
		return scoreParams{}, fmt.Errorf("read scoring settings: %w", err)
	}
	for _, row := range rows {
		applyAggregateSetting(&params, row)
	}
	return params, nil
}

func applyAggregateSetting(params *scoreParams, row model.Config) bool {
	switch row.Key {
	case "grade_jitter_weight", "grade_fail_cost_ms",
		"grade_s_min", "grade_a_min", "grade_b_min", "grade_c_min":
	default:
		return false
	}

	v, err := strconv.ParseFloat(strings.TrimSpace(row.Value), 64)
	if err != nil || math.IsInf(v, 0) || math.IsNaN(v) || v < 0 {
		// Keep the parameter default so one malformed setting cannot make
		// cleanup delete evidence without a valid aggregate update (V4).
		log.Warn().Str("key", row.Key).Str("value", row.Value).
			Msg("scoring: invalid numeric setting; using default")
		return true
	}
	switch row.Key {
	case "grade_jitter_weight":
		params.jitterWeight = v
	case "grade_fail_cost_ms":
		params.failCostMs = v
	case "grade_s_min":
		params.gradeSMin = v
	case "grade_a_min":
		params.gradeAMin = v
	case "grade_b_min":
		params.gradeBMin = v
	case "grade_c_min":
		params.gradeCMin = v
	}
	return true
}

// loadDirectRecords fetches the last 20 direct deep checks for one node+tag,
// newest first. Scoring and explanation share this loader so the explanation
// always describes the same window, in the same deterministic order, with the
// same fallback (audit 4-7).
func (s *Service) loadDirectRecords(ctx context.Context, nodeID uuid.UUID, checkerTag string, since time.Time) ([]model.NodeDeepCheck, error) {
	var records []model.NodeDeepCheck
	load := func(cutoff time.Time) error {
		records = nil
		// Only DIRECT measurements describe this node. Borrowed/inferred rows are
		// deliberately excluded from score, grade and EWMA.
		q := s.db.WithContext(ctx).Where("node_id = ? AND checker_tag = ? AND source = ?", nodeID, checkerTag, "direct")
		if !cutoff.IsZero() {
			cutoff = cutoff.UTC()
			q = q.Where("checked_at >= ?", cutoff)
		}
		if err := q.Order("checked_at DESC, id DESC").Limit(20).Find(&records).Error; err != nil {
			return err
		}
		// Defence in depth: the query already filters on source, and this guard keeps
		// a future caller from slipping borrowed rows past the scorer.
		records = filterDirect(records)
		return nil
	}
	if err := load(since); err != nil {
		return nil, err
	}

	// NOTE: an earlier revision borrowed fresh records from a sibling node on the
	// same entry+SNI when this node had none. That silently manufactured freshness:
	// ~47% of the pool's grades came from siblings while looking freshly measured.
	// Inference is no longer allowed to feed score/grade. When this node has no
	// DIRECT records after the cutoff we fall back to its own older series below,
	// and its staleness is visible through nodes.last_direct_check_at.
	if len(records) == 0 && !since.IsZero() {
		// Last resort: this node's own older series. Keeps a meaningful score (and
		// its grade) rather than zeroing a node only because it was not re-checked.
		if err := load(time.Time{}); err != nil {
			return nil, err
		}
	}
	return records, nil
}

// speedEvidenceFresh reports whether a speed reading still counts as evidence
// against the newest latency record under the given window.
func speedEvidenceFresh(evidenceAt, newestAt time.Time, maxAge time.Duration) bool {
	return newestAt.Sub(evidenceAt) <= maxAge
}

// loadSpeedEvidence returns the newest direct speed reading for one node+tag,
// independently of the 20-row latency window (audit 4-4). The reading used to
// be searched inside that window, so twenty latency-only cycles silently
// turned a measured-unusable node back into an "unmeasured" one. Evidence
// older than maxAge relative to the newest record expires to the
// unmeasured path (0). All-history fallback triggers when no post-cutoff
// speed reading exists (F1-6); a post-cutoff speed reading is always
// preferred because the first load wins. Pre-cutoff readings still expire
// through the freshness gate (audit B2-M4).
func (s *Service) loadSpeedEvidence(ctx context.Context, nodeID uuid.UUID, checkerTag string, since, newestRecordAt time.Time, maxAge time.Duration) (int, error) {
	var records []model.NodeDeepCheck
	load := func(cutoff time.Time) error {
		records = nil
		q := s.db.WithContext(ctx).
			Where("node_id = ? AND checker_tag = ? AND source = ? AND speed_kbps > 0", nodeID, checkerTag, "direct")
		if !cutoff.IsZero() {
			cutoff = cutoff.UTC()
			q = q.Where("checked_at >= ?", cutoff)
		}
		return q.Order("checked_at DESC, id DESC").Limit(1).Find(&records).Error
	}
	if err := load(since); err != nil {
		return 0, err
	}
	if len(records) == 0 && !since.IsZero() {
		if err := load(time.Time{}); err != nil {
			return 0, err
		}
	}
	if len(records) == 0 || !speedEvidenceFresh(records[0].CheckedAt, newestRecordAt, maxAge) {
		return 0, nil
	}
	return records[0].SpeedKbps, nil
}

// computeScore is the pure calculation (exported for testing).
func computeScore(
	records []model.NodeDeepCheck,
	alpha, wLatency, wStability, wSpeed, latencyCurveK, jitterLinearThresholdMs,
	latencyAnchorMs, jitterAnchorMs float64,
	curve string,
	snap *scoringSnapshot,
	speed int,
) float64 {
	if len(records) == 0 {
		return 0.0
	}
	if alpha <= 0 || alpha > 1 {
		alpha = 0.7
	}
	if latencyAnchorMs <= 0 {
		latencyAnchorMs = defaultLatencyAnchorMs
	}
	if jitterAnchorMs <= 0 {
		jitterAnchorMs = defaultJitterAnchorMs
	}

	// Step 1 — EWMA accumulators.
	var sumW, sumLatency, sumJitter float64
	jits := make([]float64, 0, len(records))
	// The throughput evidence arrives as the speed parameter, selected by
	// loadSpeedEvidence independently of this latency window: a measurement
	// happens once per check_speed_refresh_hours while latency is checked every
	// cycle, so the newest record is almost always a latency-only row with
	// speed 0 — reading records[0] discarded the measurement on the very next
	// round (measured 2026-12-05: 255 of 271 nodes with a sub-400 kbps reading
	// carried 0 in their latest row, so the unusable floor never applied).

	for i, r := range records {
		latency := r.AvgLatencyMs
		jitter := r.JitterMs
		if latency == -1 {
			latency = clampAnchorMs(latencyAnchorMs)
		}
		if jitter == -1 {
			jitter = clampAnchorMs(jitterAnchorMs)
		}

		w := math.Pow(alpha, float64(i))
		sumW += w
		sumLatency += w * float64(latency)
		sumJitter += w * float64(jitter)
		jits = append(jits, float64(jitter))
	}

	weightedLatency := sumLatency / sumW
	weightedJitter := sumJitter / sumW
	if snap.JitterMedian {
		weightedJitter = medianFloat(jits)
	}

	// Step 2 — Normalise to [0,1].
	latencyX := weightedLatency / latencyAnchorMs
	jitterX := weightedJitter / jitterAnchorMs

	var scoreLatency, scoreStability float64
	if curve == curveExp {
		// Exponential decay is asymptotic, so a node at twice the anchor still
		// ranks below one at 1.5x instead of tying it at zero. Replayed against
		// the live pool on 2026-11-20 (1115 nodes): the log curve tied 359 nodes
		// at exactly 0, and its worst decile held only 2 distinct values across
		// 112 nodes — the band where the dispatcher most needs to discriminate.
		scoreLatency = math.Exp(-latencyX)
		scoreStability = math.Exp(-jitterX)
	} else {
		latencyX = clamp01(latencyX)
		scoreLatency = scoreLatencyCurve(latencyCurveK, latencyX)

		jitterX = clamp01(jitterX)
		t := clamp01(jitterLinearThresholdMs / jitterAnchorMs)
		if t <= 0 || t >= 1 {
			t = 70.0 / jitterAnchorMs
		}
		if jitterX <= t {
			scoreStability = 1.0 - jitterX
		} else {
			scoreStability = (1.0 - t) * math.Sqrt((1.0-jitterX)/(1.0-t))
		}
	}

	// Step 3 — Compute the quality score, then scale it by throughput.
	//
	// score_weight_speed is no longer read: speed stopped being a weighted slice
	// of the score and became a multiplier, so the knob would suggest a control it
	// does not have. It stays in scoreParams only so an existing config row does
	// not fail to parse; the band is set by score_speed_mult_min/max instead.
	wLatency = clamp01(wLatency)
	wStability = clamp01(wStability)
	totalQualityWeight := wLatency + wStability
	if totalQualityWeight <= 0 {
		wLatency, wStability = 0.7, 0.3
		totalQualityWeight = 1.0
	}
	wLAdj := wLatency / totalQualityWeight
	wSAdj := wStability / totalQualityWeight
	qualityScore := scoreLatency*wLAdj + scoreStability*wSAdj

	// Speed enters as a MULTIPLIER on quality, not as a weighted slice that
	// replaces it. The previous blend scored quality*(1-wSpeed) + sqrt(speed)*wSpeed,
	// which capped a perfect node at 0.91 while an unmeasured node kept its full
	// quality score of 1.0 — so measuring a node could only ever lower its rank.
	// Measured on the live pool (2026-12-05): a 4 MB/s node scored 0.749 and an
	// unmeasured one 0.800 for the same latency profile. Every node the checker
	// reached was penalised for having been measured.
	//
	// Now quality is the baseline and speed scales it by a multiplier whose
	// spread is multMax-multMin, anchored so the neutral reading maps to 1.0
	// (the band is [lo, lo+spread], not [multMin, multMax]; see speedMultiplier).
	// An unmeasured node is scored as if it sat at the pool median
	// (score_speed_neutral_kbps), so it is neither rewarded for ignorance nor
	// punished for it, and it stays comparable with measured nodes.
	//
	// The anchor and band come from the measured distribution (p50 491 kbps,
	// p75 2752, p90 20799); see defaultSpeedAnchorKbps for how they were tuned.
	// Pass the raw reading, not a neutral substitute: speedMultiplier treats 0 as
	// "never measured" (scores at the pool median, gate skipped) and a positive
	// reading as evidence. Substituting neutral here erased that distinction, so
	// every unmeasured node would have taken the gate penalty below.
	// Log scale, not sqrt. Throughput in this pool spans four orders of magnitude
	// (98 kbps at p10 to 20 MB/s at p90), and a sqrt curve spends almost all of
	// its range on the top decade: 40 KB/s and 600 KB/s differed by 0.006. Log10
	// keeps every band visible while still saturating at the anchor.
	// Clamp to 1.0: the multiplier may exceed 1 (a fast node should outrank a
	// slow one with the same latency profile), but a score above 1 breaks the
	// grade thresholds and every downstream "score >= 0.70" gate in a way that is
	// invisible until something divides by it. Measured 2026-12-05: nodes scored
	// 1.062 and 1.070 before this clamp.
	score := math.Min(1.0, qualityScore*speedMultiplier(float64(speed), snap))
	// No throughput evidence cannot be top grade: see defaultUnmeasuredScoreCap.
	cap := snap.unmeasuredCap()
	capped := cap > 0 && speed <= 0
	if capped {
		score = math.Min(score, cap)
	}
	return quantizeScore(score, cap, capped)
}

// quantizeScore rounds to 6 decimal places without ever rounding a capped
// score above its cap: cap 0.8499999 must stay below the 0.85 S line, not
// round up to it (F11). Shared by computeScore and ExplainScore so the
// stored score and its explanation cannot disagree.
func quantizeScore(score, cap float64, capped bool) float64 {
	rounded := math.Round(score*1e6) / 1e6
	if capped && rounded > cap {
		rounded = math.Floor(cap*1e6) / 1e6
	}
	return rounded
}

// speedMultiplier maps a throughput reading (kbps) onto the multiplier applied
// to a node's quality score. Defined once so tests cannot drift from the curve.
//
// Log10, not sqrt: throughput spans four orders of magnitude in this pool, and a
// sqrt curve spends nearly all its range on the top decade.
//
// The ratio is measured RELATIVE TO the neutral (pool-median) reading; the
// band width is the spread multMax-multMin, shifted so neutral maps to
// exactly 1.0. That makes the neutral case exactly 1.0 by
// construction. An unnormalised band does not: with 0.45..1.15 over a 500 kbps
// neutral the neutral point lands at 0.869, so every unmeasured node silently
// loses 13% of its quality score — measured on 2026-12-05, the subscription
// dropped from 87 to 64 nodes purely from that shift.
func speedMultiplier(kbps float64, snap *scoringSnapshot) float64 {
	// A reading of 0 means "never measured", not "measured as zero". Those nodes
	// are scored at the pool median so that being unmeasured neither rewards nor
	// punishes them; the gate below must therefore skip them, or it would silently
	// turn "not yet measured" into a penalty. Measured 2026-12-05: making the
	// neutral point non-neutral on its own moved the subscription from 87 to 64.
	measured := kbps > 0
	if !measured {
		kbps = snap.neutral()
	}
	anchor := math.Max(snap.anchor(), 10)
	neutral := math.Max(snap.neutral(), 1)
	// Position on the log scale, 0 at 1 kbps and 1 at the anchor.
	pos := func(v float64) float64 {
		return clamp01(math.Log10(math.Max(v, 1)) / math.Log10(anchor))
	}
	// The band is anchored so the neutral (pool-median) reading maps to exactly
	// 1.0: the spread is fixed by the configured min/max, but the whole band
	// shifts until neutral sits at the identity point. Without that shift an
	// unmeasured node loses part of its quality score for no reason — measured
	// 2026-12-05, the subscription fell from 87 to 64 nodes on that alone.
	spread := math.Max(snap.multMax()-snap.multMin(), 0)
	lo := 1.0 - spread*pos(neutral)
	mult := lo + spread*pos(kbps)

	// The log curve alone cannot express this: 320 kbps (40 KB/s) sits only 1.6x
	// below the 500 kbps neutral on a log scale, so no spread in [0.8, 2.0] pushed
	// it under the 0.70 gate (best case 0.759, measured 2026-12-05). But 40 KB/s
	// cannot load a page whatever its latency, so this is a rule, not a curve.
	// Only a measured reading can be unusable: an unmeasured node sits at
	// the neutral point, and a dirty config with neutral < unusable must
	// not zero every unmeasured node (the gate below skips them likewise).
	if measured && kbps < snap.unusable() {
		return 0
	}

	// The band is monotonic in throughput, but it only multiplies quality — and
	// quality is carried by latency and jitter, which are not bounded by the
	// band. A 4.4 Mbps node at 45 ms therefore reached score 1.000 on 2026-12-06
	// alongside a 512 Mbps node. Below the gate, scale the band down so a slow
	// node cannot ride low latency into the top band. See defaultSpeedGateKbps.
	if gate := snap.gate(); gate > 0 && measured && kbps < gate {
		mult *= snap.gatePenalty()
	}
	return math.Max(0, mult)
}

// ExplainNode returns the score breakdown for one node using the same params
// the scorer reads, so the UI shows exactly what produced the stored score.
//
// It reads the node's recent deep checks the way ComputeAndUpdateTagScore does
// (newest first, capped at the same window) rather than re-deriving anything,
// so a change to that window cannot make the explanation disagree with the
// number beside it.
func (s *Service) ExplainNode(ctx context.Context, nodeID uuid.UUID, checkerTag string) (Breakdown, error) {
	params, err := s.loadParams(ctx)
	if err != nil {
		return Breakdown{}, err
	}
	snap := params.snapshot()

	// The shared loaders keep the explanation on the scorer's exact window,
	// order, fallback and speed evidence, so it cannot drift from the stored
	// number (audit 4-7).
	records, err := s.loadDirectRecords(ctx, nodeID, checkerTag, params.historySince)
	if err != nil {
		return Breakdown{}, err
	}
	var newestRecordAt time.Time
	if len(records) > 0 {
		newestRecordAt = records[0].CheckedAt
	}
	speed, err := s.loadSpeedEvidence(ctx, nodeID, checkerTag, params.historySince, newestRecordAt, params.speedEvidenceMaxAge)
	if err != nil {
		return Breakdown{}, err
	}
	breakdown := ExplainScore(records, BreakdownParams{
		Alpha:                   params.alpha,
		WLatency:                params.wLatency,
		WStability:              params.wStability,
		LatencyCurveK:           params.latencyCurveK,
		JitterLinearThresholdMs: params.jitterThresholdMs,
		LatencyAnchorMs:         params.latencyAnchorMs,
		JitterAnchorMs:          params.jitterAnchorMs,
		Curve:                   params.curve,
	}, snap, speed)
	var stored model.NodeTagScore
	if err := s.db.WithContext(ctx).Where("node_id = ? AND checker_tag = ?", nodeID, checkerTag).First(&stored).Error; err == nil {
		breakdown.Stale = stored.ParamsFingerprint == "" || stored.ParamsFingerprint != paramsFingerprint(params, snap)
	} else if errors.Is(err, gorm.ErrRecordNotFound) {
		breakdown.Stale = true
	} else {
		return Breakdown{}, err
	}
	return breakdown, nil
}

// Breakdown explains how a node's score was formed.
//
// It exists because the score alone is opaque: a node at 0.62 could be fast and
// far away or slow and close, and the two deserve different treatment. The UI
// shows these parts so an operator can tell "dropped for speed" from "dropped
// for latency" without reading the formula.
type Breakdown struct {
	// Quality is the latency+stability part, before throughput scales it.
	Quality float64 `json:"quality"`
	// LatencyScore and StabilityScore are the two inputs to Quality.
	LatencyScore   float64 `json:"latency_score"`
	StabilityScore float64 `json:"stability_score"`
	// WeightedLatencyMs is the EWMA latency actually used, in milliseconds.
	WeightedLatencyMs float64 `json:"weighted_latency_ms"`
	WeightedJitterMs  float64 `json:"weighted_jitter_ms"`
	// SpeedKbps is the reading used; 0 means no measurement was available.
	SpeedKbps int `json:"speed_kbps"`
	// SpeedMultiplier scales Quality; 1.0 is neutral, 0 means unusable.
	SpeedMultiplier float64 `json:"speed_multiplier"`
	// ScoreCap is the ceiling applied to an unmeasured score, when enabled.
	ScoreCap float64 `json:"score_cap"`
	// CapApplied reports whether ScoreCap limited the final score.
	CapApplied bool `json:"cap_applied"`
	// Score is the final value after multiplier and optional cap.
	Score float64 `json:"score"`
	// Stale reports that the stored score used different scoring parameters.
	Stale bool `json:"stale"`
}

// ExplainScore recomputes the breakdown for a set of deep-check records.
//
// It mirrors computeScore step for step. The duplication is deliberate:
// computeScore returns only the final number, and threading a struct through it
// would make every caller carry fields it never reads. A test pins the two
// together so they cannot drift.
func ExplainScore(records []model.NodeDeepCheck, params BreakdownParams, snap *scoringSnapshot, speed int) Breakdown {
	if len(records) == 0 {
		return Breakdown{}
	}
	alpha := params.Alpha
	if alpha <= 0 || alpha > 1 {
		alpha = 0.7
	}
	latencyAnchorMs := params.LatencyAnchorMs
	if latencyAnchorMs <= 0 {
		latencyAnchorMs = defaultLatencyAnchorMs
	}
	jitterAnchorMs := params.JitterAnchorMs
	if jitterAnchorMs <= 0 {
		jitterAnchorMs = defaultJitterAnchorMs
	}

	var sumW, sumLatency, sumJitter float64
	jits := make([]float64, 0, len(records))
	for i, r := range records {
		latency := r.AvgLatencyMs
		jitter := r.JitterMs
		if latency == -1 {
			latency = clampAnchorMs(latencyAnchorMs)
		}
		if jitter == -1 {
			jitter = clampAnchorMs(jitterAnchorMs)
		}
		w := math.Pow(alpha, float64(i))
		sumW += w
		sumLatency += w * float64(latency)
		sumJitter += w * float64(jitter)
		jits = append(jits, float64(jitter))
	}
	if sumW <= 0 {
		return Breakdown{}
	}
	weightedLatency := sumLatency / sumW
	weightedJitter := sumJitter / sumW
	if snap.JitterMedian {
		weightedJitter = medianFloat(jits)
	}

	latencyX := weightedLatency / latencyAnchorMs
	jitterX := weightedJitter / jitterAnchorMs
	var scoreLatency, scoreStability float64
	if params.Curve == curveExp {
		scoreLatency = math.Exp(-latencyX)
		scoreStability = math.Exp(-jitterX)
	} else {
		latencyX = clamp01(latencyX)
		scoreLatency = scoreLatencyCurve(params.LatencyCurveK, latencyX)
		jitterX = clamp01(jitterX)
		t := clamp01(params.JitterLinearThresholdMs / jitterAnchorMs)
		if t <= 0 || t >= 1 {
			t = 70.0 / jitterAnchorMs
		}
		if jitterX <= t {
			scoreStability = 1.0 - jitterX
		} else {
			scoreStability = (1.0 - t) * math.Sqrt((1.0-jitterX)/(1.0-t))
		}
	}

	wLatency := clamp01(params.WLatency)
	wStability := clamp01(params.WStability)
	totalQualityWeight := wLatency + wStability
	if totalQualityWeight <= 0 {
		wLatency, wStability = 0.7, 0.3
		totalQualityWeight = 1.0
	}
	quality := scoreLatency*(wLatency/totalQualityWeight) + scoreStability*(wStability/totalQualityWeight)

	// Raw reading: 0 means never measured. See computeScore for why this is not
	// pre-substituted with the neutral point.
	mult := speedMultiplier(float64(speed), snap)

	score := math.Min(1.0, quality*mult)
	// Mirror computeScore exactly: the explanation must not disagree with the
	// number stored for the same node.
	cap := snap.unmeasuredCap()
	capped := cap > 0 && speed <= 0
	if capped {
		score = math.Min(score, cap)
	}
	capApplied := capped && score < math.Min(1.0, quality*mult)
	return Breakdown{
		Quality:           quality,
		LatencyScore:      scoreLatency,
		StabilityScore:    scoreStability,
		WeightedLatencyMs: weightedLatency,
		WeightedJitterMs:  weightedJitter,
		SpeedKbps:         speed,
		SpeedMultiplier:   mult,
		ScoreCap:          cap,
		CapApplied:        capApplied,
		// Same 6-decimal rounding as the stored score, so the explanation
		// never disagrees with the number beside it (audit 4-7).
		Score: quantizeScore(score, cap, capped),
	}
}

// BreakdownParams carries the knobs ExplainScore needs.
type BreakdownParams struct {
	Alpha                   float64
	WLatency                float64
	WStability              float64
	LatencyCurveK           float64
	JitterLinearThresholdMs float64
	LatencyAnchorMs         float64
	JitterAnchorMs          float64
	Curve                   string
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func paramsFingerprint(p scoreParams, snap *scoringSnapshot) string {
	// jitterMode and historySince both change the number computeScore produces,
	// so they belong in the fingerprint; omitting them let a row keep claiming
	// to describe settings it was never computed under.
	jitterMode := "mean"
	if snap.JitterMedian {
		jitterMode = "median"
	}
	historySince := "none"
	if !p.historySince.IsZero() {
		// RFC3339 truncates to seconds: two cutoffs inside one second would
		// fingerprint identically (P1-D).
		historySince = p.historySince.UTC().Format(time.RFC3339Nano)
	}
	raw := fmt.Sprintf("%.17g|%.17g|%.17g|%.17g|%.17g|%.17g|%.17g|%.17g|%.17g|%.17g|%.17g|%.17g|%.17g|%.17g|%s|%.17g|%.17g|%.17g|%.17g|%.17g|%.17g|%.17g|%s|%s|%d", p.alpha, p.wLatency, p.wStability, p.speedAnchorKbps, p.speedNeutralKbps, p.speedMultMin, p.speedMultMax, p.speedUnusableKbps, p.speedGateKbps, p.speedGatePenalty, p.unmeasuredCap, p.latencyCurveK, p.jitterThresholdMs, p.latencyAnchorMs, p.curve, p.jitterAnchorMs, p.jitterWeight, p.failCostMs, p.gradeSMin, p.gradeAMin, p.gradeBMin, p.gradeCMin, jitterMode, historySince, p.speedEvidenceMaxAge.Nanoseconds())
	h := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(h[:])
}

// A missing key uses the seed default. A failed read must never overwrite
// the previous snapshot, its expiry, or a persisted score.
func (s *Service) loadParams(ctx context.Context) (scoreParams, error) {
	s.mu.RLock()
	if time.Now().Before(s.paramsExpireAt) {
		params := s.params
		s.mu.RUnlock()
		return params, nil
	}
	// Capture the generation before releasing the lock so a load that races
	// a publish/invalidation cannot overwrite the newer cache. The DB read
	// below runs OUTSIDE s.mu: holding the write lock across it deadlocked
	// against DB-connection holders that needed s.mu (audit R11/A2).
	generation := s.paramsGeneration
	s.mu.RUnlock()

	defaults := scoreParams{
		speedEvidenceMaxAge: defaultSpeedEvidenceMaxAge,
		alpha:               0.7,
		wLatency:            0.7,
		wStability:          0.3,
		wSpeed:              0.55,
		speedAnchorKbps:     defaultSpeedAnchorKbps,
		speedNeutralKbps:    defaultSpeedNeutralKbps,
		speedMultMin:        defaultSpeedMultMin,
		speedMultMax:        defaultSpeedMultMax,
		speedUnusableKbps:   defaultSpeedUnusableKbps,
		speedGateKbps:       defaultSpeedGateKbps,
		speedGatePenalty:    defaultSpeedGatePenalty,
		unmeasuredCap:       defaultUnmeasuredScoreCap,
		latencyCurveK:       0.3,
		jitterThresholdMs:   70,
		latencyAnchorMs:     defaultLatencyAnchorMs,
		jitterAnchorMs:      defaultJitterAnchorMs,
		curve:               curveLog,
		jitterWeight:        defaultJitterWeight,
		failCostMs:          defaultFailCostMs,
		gradeSMin:           defaultGradeSMin,
		gradeAMin:           defaultGradeAMin,
		gradeBMin:           defaultGradeBMin,
		gradeCMin:           defaultGradeCMin,
	}
	keys := make([]string, 0, len(scoreAffectingKeys))
	for key := range scoreAffectingKeys {
		keys = append(keys, key)
	}
	var rows []model.Config
	if err := s.db.WithContext(ctx).Where("key IN ?", keys).Find(&rows).Error; err != nil {
		return scoreParams{}, fmt.Errorf("read scoring settings: %w", err)
	}
	params := defaults
	median := uint64(1)
	for _, row := range rows {
		// The cutoff is an RFC3339 timestamp, not a float: parse it before the
		// numeric guard below, which would otherwise skip the row entirely.
		if row.Key == "score_curve" {
			switch strings.ToLower(strings.TrimSpace(row.Value)) {
			case curveExp:
				params.curve = curveExp
			case curveLog:
				params.curve = curveLog
			default:
				log.Warn().Str("key", row.Key).Str("value", row.Value).Msg("scoring: invalid curve value; using default")
			}
			continue
		}
		if row.Key == "score_history_since" {
			if ts, err := time.Parse(time.RFC3339, strings.TrimSpace(row.Value)); err == nil {
				params.historySince = ts
			} else if strings.TrimSpace(row.Value) != "" {
				log.Warn().Str("key", row.Key).Str("value", row.Value).Msg("scoring: invalid history cutoff; ignoring")
			}
			continue
		}
		if row.Key == "score_jitter_aggregate" {
			switch strings.ToLower(strings.TrimSpace(row.Value)) {
			case "mean":
				median = 0
			case "median":
				median = 1
			default:
				log.Warn().Str("key", row.Key).Str("value", row.Value).Msg("scoring: invalid jitter aggregate; using median")
				median = 1
			}
			continue
		}
		if applyAggregateSetting(&params, row) {
			continue
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(row.Value), 64)
		if err != nil || math.IsInf(v, 0) || math.IsNaN(v) || v < 0 {
			// One bad row must not block scoring for the whole pool:
			// keep this parameter's default, warn, and carry on (V4).
			// All numeric scoring parameters are non-negative quantities.
			log.Warn().Str("key", row.Key).Str("value", row.Value).Msg("scoring: invalid numeric setting; using default")
			continue
		}
		switch row.Key {
		case "score_decay_alpha":
			params.alpha = v
		case "score_weight_latency":
			params.wLatency = v
		case "score_weight_stability":
			params.wStability = v
		case "score_speed_anchor_kbps":
			params.speedAnchorKbps = v
		case "score_speed_neutral_kbps":
			params.speedNeutralKbps = v
		case "score_speed_mult_min":
			params.speedMultMin = v
		case "score_speed_mult_max":
			params.speedMultMax = v
		case "score_speed_unusable_kbps":
			params.speedUnusableKbps = v
		case "score_speed_gate_kbps":
			params.speedGateKbps = v
		case "score_speed_gate_penalty":
			params.speedGatePenalty = v
		case "score_unmeasured_max":
			params.unmeasuredCap = v
		case "score_latency_curve_k":
			params.latencyCurveK = v
		case "score_jitter_linear_threshold_ms":
			params.jitterThresholdMs = v
		case "score_max_latency_ms":
			params.latencyAnchorMs = v
		case "score_max_jitter_ms":
			params.jitterAnchorMs = v
		case "check_speed_refresh_hours":
			params.speedEvidenceMaxAge = speedEvidenceMaxAgeFor(v)
		}
	}
	// The snapshot is bundled into params so a scorer holding this
	// generation keeps using it after a later refresh swaps the global
	// (P1-A). It is only published to scoringSnap inside storeParams, and
	// only if this load was not superseded (audit R11/A2).
	params.snap = &scoringSnapshot{
		SpeedAnchorKbps:   params.speedAnchorKbps,
		SpeedNeutralKbps:  params.speedNeutralKbps,
		SpeedMultMin:      params.speedMultMin,
		SpeedMultMax:      params.speedMultMax,
		SpeedUnusableKbps: params.speedUnusableKbps,
		SpeedGateKbps:     params.speedGateKbps,
		SpeedGatePenalty:  params.speedGatePenalty,
		UnmeasuredCap:     params.unmeasuredCap,
		JitterMedian:      median == 1,
	}
	return s.storeParams(generation, params), nil
}

// storeParams publishes a scoring-params load only if no newer publish or
// invalidation landed while it was reading (audit R11/A2). Storing a stale
// load would overwrite the fresh cache for a whole TTL; instead the newer
// entry is served when fresh, otherwise the loaded params are returned
// unstored. scoringSnap is only swapped on a real publish so readers never
// observe a generation the cache rejected. Mirrors storeAggParams.
func (s *Service) storeParams(generation uint64, params scoreParams) scoreParams {
	s.mu.Lock()
	defer s.mu.Unlock()
	if generation != s.paramsGeneration {
		if time.Now().Before(s.paramsExpireAt) {
			return s.params
		}
		return params
	}
	// Publish the whole generation in one pointer swap (P1-A): a scorer that
	// reads several of these getters never sees a half-applied loadParams.
	scoringSnap.Store(params.snap)
	s.params = params
	s.paramsExpireAt = time.Now().Add(scoreParamsTTL)
	// F1-12: publish the same grade parameters and expiry for aggregate loads.
	s.aggParams = params
	s.aggExpireAt = s.paramsExpireAt
	s.aggGeneration++
	// Bump so any concurrent stale load sees the change and drops its result.
	s.paramsGeneration++
	return params
}

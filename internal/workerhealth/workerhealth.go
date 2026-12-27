package workerhealth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type State string

const (
	Healthy  State = "healthy"
	Degraded State = "degraded"
	Open     State = "open"
	HalfOpen State = "half_open"
)

// Calibration constants (2026-11-18 replay; see package comment).
const (
	DegradeRatio     = 1.5
	DegradeAbsMs     = 400
	RecoverRatio     = 1.2
	MinCfSamples     = 20
	MinAirSamples    = 5
	OpenAfterBad     = 2
	HealthyAfterGood = 2
	// InconclusiveDecayRounds and InconclusiveDecayTTL bound how long a latched
	// non-healthy state may survive without fresh confirming evidence. A round
	// that cannot be classified (airport cohort too thin) must not sustain a
	// punishment: degraded/open used to freeze forever, throttling one Worker to
	// a single entry per region (measured: a shared Worker stayed degraded ~14h).
	// Whichever bound is reached first steps the state toward healthy.
	InconclusiveDecayRounds = 2
	InconclusiveDecayTTL    = 12 * time.Hour
	// MaxWorkerIDLen is both the DNS name limit for an SNI and the widened
	// worker_health column width. D-01 skips externally supplied values beyond
	// this limit before they can reach a database write.
	MaxWorkerIDLen = 253
)

type RoundKind string

const (
	RoundBad          RoundKind = "bad"
	RoundNormal       RoundKind = "normal"
	RoundGood         RoundKind = "good"
	RoundInconclusive RoundKind = "inconclusive"
)

// Classify scores one run's cohorts. cfValid counts samples that actually
// measured a latency; cfTotal counts every sample in the cohort, failed ones
// included. The two are told apart because they mean different things:
//
//   - cfTotal > 0 with cfValid == 0 is FAILURE EVIDENCE — every probe the
//     Worker served failed. That is a decisive RoundBad: it keeps an open
//     breaker open (the inconclusive decay must not revive a dead Worker
//     after two thin rounds) and starts punishing a healthy one.
//   - cfValid > 0 but under MinCfSamples is THIN evidence — RoundInconclusive,
//     which the decay machinery steps toward healthy as designed.
//
// The all-failed check runs BEFORE the airport gate (round 3 finding: the
// airport cohort being thin must not swallow decisive CF failure evidence —
// that is the path a dead Worker rode the decay back to healthy). An absent
// CF cohort (cfTotal == 0) and a thin airport control group are both
// inconclusive: absent evidence must not punish.
func Classify(cfMed float64, cfValid, cfTotal, airMed, airValid int) RoundKind {
	if cfTotal > 0 && cfValid == 0 {
		return RoundBad
	}
	if airValid < MinAirSamples || airMed <= 0 {
		return RoundInconclusive
	}
	if cfValid < MinCfSamples {
		return RoundInconclusive
	}
	ratio := float64(cfMed) / float64(airMed)
	if ratio > DegradeRatio && cfMed > DegradeAbsMs {
		return RoundBad
	}
	if ratio <= RecoverRatio {
		return RoundGood
	}
	return RoundNormal
}

// Next advances the breaker one round.
//
// Decisive rounds (bad/normal/good) run the reviewed transitions unchanged and
// reset the inconclusive streak. An INCONCLUSIVE round used to be a pure no-op,
// which let a latched degraded/open state persist forever whenever the airport
// control cohort stayed under MinAirSamples — the Worker then throttled to one
// entry per region (open: dropped entirely) with no path back. Now an
// inconclusive round steps a non-healthy state toward healthy once either
// InconclusiveDecayRounds consecutive inconclusive rounds or the
// InconclusiveDecayTTL dwell (dwellExpired) is reached:
// degraded->healthy, half_open->healthy, open->half_open. Healthy is never moved
// by an inconclusive round. This matches the rest of the system: absent evidence
// must not punish (cfquota unknown=keep, path unprobed!=failed).
func Next(state State, kind RoundKind, consBad, consGood, consIncon int, dwellExpired bool) (State, int, int, int) {
	// Unknown/corrupt states (manual DB edits, old versions) used to persist
	// forever and block inconclusive decay. Normalize to Healthy and clear
	// streaks so the next round starts from a known state.
	switch state {
	case Healthy, Degraded, Open, HalfOpen:
	default:
		state = Healthy
		consBad, consGood, consIncon = 0, 0, 0
	}
	if kind == RoundInconclusive {
		if state == Healthy {
			return Healthy, consBad, consGood, 0
		}
		consIncon++
		if consIncon >= InconclusiveDecayRounds || dwellExpired {
			switch state {
			case Degraded, HalfOpen:
				return Healthy, 0, 0, 0
			case Open:
				return HalfOpen, 0, 0, 0
			}
		}
		return state, consBad, consGood, consIncon
	}
	consIncon = 0
	switch state {
	case Healthy:
		if kind == RoundBad {
			return Degraded, 1, 0, 0
		}
		return Healthy, 0, 0, 0
	case Degraded:
		if kind == RoundBad {
			consBad++
			if consBad >= OpenAfterBad {
				return Open, 0, 0, 0
			}
			return Degraded, consBad, 0, 0
		}
		return Healthy, 0, 0, 0
	case Open:
		if kind == RoundGood {
			// Enter half_open; the good-round counter restarts from zero here so
			// promotion requires two good rounds counted while inside half_open,
			// matching the reviewed state machine.
			return HalfOpen, 0, 0, 0
		}
		return Open, 0, 0, 0
	case HalfOpen:
		if kind == RoundBad {
			return Open, 0, 0, 0
		}
		if kind == RoundGood {
			consGood++
			if consGood >= HealthyAfterGood {
				return Healthy, 0, 0, 0
			}
			return HalfOpen, 0, consGood, 0
		}
		return HalfOpen, 0, 0, 0
	}
	return state, consBad, consGood, 0
}

type Aggregates struct {
	WorkerID  string
	CfN       int
	CfMedEff  int
	AirN      int
	AirMedEff int
	EntryN    int
}

func workerSNISQL(dialect, raw string) string {
	if dialect == "sqlite" {
		return "coalesce(nullif(CASE WHEN json_valid(" + raw + ") THEN json_extract(" + raw + ", '$.servername') END, ''), nullif(CASE WHEN json_valid(" + raw + ") THEN json_extract(" + raw + ", '$.sni') END, ''))"
	}
	return "coalesce(nullif(paily_safe_jsonb(" + raw + ")->>'servername',''), nullif(paily_safe_jsonb(" + raw + ")->>'sni',''))"
}

func workerIPShapeSQL(dialect, server string) string {
	if dialect == "sqlite" {
		return "((" + server + " GLOB '[0-9]*.[0-9]*.[0-9]*.[0-9]*' AND " + server + " NOT GLOB '*[^0-9.]*' AND " + server + " NOT GLOB '*..*' AND " + server + " NOT GLOB '*.*.*.*.*' AND " + server + " NOT GLOB '.*' AND " + server + " NOT GLOB '*.') OR " + server + " LIKE '%:%')"
	}
	return "(" + server + " ~ '^[0-9]{1,3}([.][0-9]{1,3}){3}$' OR " + server + " LIKE '%:%')"
}

// discreteMedian mirrors percentile_disc(0.5): the first value whose
// cumulative distribution reaches 0.5.
func discreteMedian(values []float64) *float64 {
	if len(values) == 0 {
		return nil
	}
	sort.Float64s(values)
	median := values[(len(values)-1)/2]
	return &median
}

// EvaluateRun aggregates one run's DIRECT deep checks into a per-Worker
// breaker verdict and advances worker_health.
//
// Two defects kept this function a no-op until 2026-11-22:
//
//  1. GORM's Scan maps by COLUMN NAME, never by position: a result column
//     with no matching struct field (or db name) is silently dropped into a
//     throwaway variable. count(*)/count(DISTINCT ...)/percentile_disc carried
//     no aliases, so every row arrived with N=0 and Med=nil, Classify() always
//     answered RoundInconclusive, and the breaker never ran.
//  2. Next() returns the advance counters, but they were discarded and the
//     upsert never wrote cons_bad/cons_good. half_open promotes only after two
//     consecutive good rounds, and open fires on the second consecutive bad
//     one, so pinning the counters at zero made the machine unable to leave
//     half_open — or to reach open even once the aliases were fixed.
func EvaluateRun(ctx context.Context, db *gorm.DB, runID string) error {
	type cfRow struct {
		SNI   string   `gorm:"column:sni"`
		N     int      `gorm:"column:n"`
		Valid int      `gorm:"column:valid"`
		Ents  int      `gorm:"column:ents"`
		Med   *float64 `gorm:"column:med"`
	}
	var cfs []cfRow
	type cfDetailRow struct {
		SNI    string   `gorm:"column:sni"`
		Server string   `gorm:"column:server"`
		Val    *float64 `gorm:"column:val"`
	}
	// Scope: the cohort must be "served by a backend the project operates", not
	// "named CF-". The name-prefix test split one Worker across aliases: measured
	// 2026-11-23, one self-built Worker had 456 nodes but only 35 matched
	// CF-%, because 149 of them are named HKG-*. Those sat outside the breaker
	// while still being distributed, so an open Worker kept shipping them.
	//
	// The shape test (servername set, server is an IP) is only safe together with
	// the origin test: alone it also matches airport nodes pointing an IP at a
	// decoy SNI (AGENTS 6b), and a bogus Worker opening the breaker drops real
	// nodes. The airport cohort is the control group, so q2 excludes whatever q1
	// counted and the two stay disjoint.
	//
	// "self-built" resolves exactly as distribution.originPrefixResolver does it:
	// a source whose origin is self-built, or the CF apex subscription. The
	// breaker and the [自建] label must never disagree about who a Worker serves.
	dialect := db.Dialector.Name()
	sniExpr := workerSNISQL(dialect, "n.raw")
	// S05-03: the Worker identity is case-insensitive; distribution
	// lowercases its side, so the stored identity must too.
	normalizedSNIExpr := "lower(" + sniExpr + ")"
	ipShapeExpr := workerIPShapeSQL(dialect, "nd.server")
	q1 := fmt.Sprintf(`WITH dc AS (
	SELECT node_id, avg_latency_ms, jitter_ms
	FROM node_deep_checks
	WHERE check_run_id = @run_id AND source = 'direct'
), nd AS (
	SELECT n.id, n.server, %s AS sni,
	       max(CASE WHEN s.origin = 'self-built' OR s.identifier = 'cf-apex-sub' THEN 1 ELSE 0 END) AS is_worker
	FROM nodes n
	JOIN dc x ON x.node_id = n.id
	LEFT JOIN node_sources ns ON ns.node_id = n.id
	LEFT JOIN sources s ON s.id = ns.source_id
	WHERE n.archived_at IS NULL
	GROUP BY n.id, n.server, %s
)
SELECT nd.sni AS sni,
       nd.server AS server,
       CASE WHEN dc.avg_latency_ms >= 0
            THEN dc.avg_latency_ms + 2*dc.jitter_ms
       END AS val
FROM dc
JOIN nd ON nd.id = dc.node_id
WHERE nd.is_worker = 1
  AND nd.sni <> ''
  AND %s`, normalizedSNIExpr, normalizedSNIExpr, ipShapeExpr)
	var cfDetails []cfDetailRow
	if err := db.WithContext(ctx).Raw(q1, sql.Named("run_id", runID)).Scan(&cfDetails).Error; err != nil {
		return fmt.Errorf("workerhealth: cf aggregate: %w", err)
	}
	type airDetailRow struct {
		Val *float64 `gorm:"column:val"`
	}
	q2 := `WITH dc AS (
	SELECT node_id, avg_latency_ms, jitter_ms
	FROM node_deep_checks
	WHERE check_run_id = @run_id AND source = 'direct'
), nd AS (
	SELECT n.id,
	       max(CASE WHEN s.origin = 'self-built' OR s.identifier = 'cf-apex-sub' THEN 1 ELSE 0 END) AS is_worker,
	       max(CASE WHEN s.origin IN ('paid-airport','public-airport') THEN 1 ELSE 0 END) AS is_airport
	FROM nodes n
	JOIN dc x ON x.node_id = n.id
	LEFT JOIN node_sources ns ON ns.node_id = n.id
	LEFT JOIN sources s ON s.id = ns.source_id
	WHERE n.archived_at IS NULL
	GROUP BY n.id
)
SELECT CASE WHEN dc.avg_latency_ms >= 0
            THEN dc.avg_latency_ms + 2*dc.jitter_ms
       END AS val
FROM dc
JOIN nd ON nd.id = dc.node_id
WHERE nd.is_airport = 1
  AND nd.is_worker = 0`
	var airDetails []airDetailRow
	if err := db.WithContext(ctx).Raw(q2, sql.Named("run_id", runID)).Scan(&airDetails).Error; err != nil {
		return fmt.Errorf("workerhealth: airport aggregate: %w", err)
	}

	// Aggregate in Go: percentile_disc and bool_or have no SQLite
	// equivalent, and the detail set is one row per checked node. A
	// latency of 0 is a real measurement; -1 is the failure sentinel
	// (B05-01).
	type cfBucket struct {
		n       int
		valid   int
		servers map[string]struct{}
		values  []float64
	}
	cfBuckets := make(map[string]*cfBucket)
	for _, row := range cfDetails {
		bucket := cfBuckets[row.SNI]
		if bucket == nil {
			bucket = &cfBucket{servers: make(map[string]struct{})}
			cfBuckets[row.SNI] = bucket
		}
		bucket.n++
		bucket.servers[row.Server] = struct{}{}
		if row.Val != nil {
			bucket.valid++
			bucket.values = append(bucket.values, *row.Val)
		}
	}
	cfs = make([]cfRow, 0, len(cfBuckets))
	for sni, bucket := range cfBuckets {
		cfs = append(cfs, cfRow{
			SNI:   sni,
			N:     bucket.n,
			Valid: bucket.valid,
			Ents:  len(bucket.servers),
			Med:   discreteMedian(bucket.values),
		})
	}

	airValues := make([]float64, 0, len(airDetails))
	airValid := 0
	for _, row := range airDetails {
		if row.Val != nil {
			airValid++
			airValues = append(airValues, *row.Val)
		}
	}
	airN := len(airDetails)
	airMed := 0
	if median := discreteMedian(airValues); median != nil {
		airMed = int(*median)
	}
	// Workers already non-healthy that produced no direct CF row this round
	// still carry evidence of absence: run them through the same inconclusive
	// state machine (cfTotal == 0 always classifies inconclusive) so streak,
	// TTL decay and LastEvaluatedRunID advance instead of freezing forever.
	var nonHealthyIDs []string
	if err := db.WithContext(ctx).Raw(
		"SELECT worker_id FROM worker_health WHERE state <> ?", string(Healthy),
	).Scan(&nonHealthyIDs).Error; err != nil {
		return fmt.Errorf("workerhealth: list non-healthy workers: %w", err)
	}
	present := make(map[string]struct{}, len(cfs))
	for _, row := range cfs {
		present[row.SNI] = struct{}{}
	}
	var missing []cfRow
	for _, id := range nonHealthyIDs {
		if id == "" || len(id) > MaxWorkerIDLen {
			continue
		}
		if _, ok := present[id]; ok {
			continue
		}
		missing = append(missing, cfRow{SNI: id})
	}
	sort.Slice(missing, func(i, j int) bool { return missing[i].SNI < missing[j].SNI })
	cfs = append(cfs, missing...)
	now := time.Now().UTC()
	// Run completion times, cached across workers: the stale-replay
	// guard below compares this run against each row's last evaluated
	// run, which is normally the same previous run for every worker.
	runTimes := make(map[string]*time.Time)
	runCompletedAt := func(tx *gorm.DB, id string) (*time.Time, error) {
		if at, ok := runTimes[id]; ok {
			return at, nil
		}
		var run model.CheckerRun
		err := tx.Select("completed_at").Where("id = ?", id).Take(&run).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			runTimes[id] = nil
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		at := run.CompletedAt
		runTimes[id] = &at
		return &at, nil
	}
	var workerErr error
	for _, row := range cfs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if row.SNI == "" {
			continue
		}
		if len(row.SNI) > MaxWorkerIDLen {
			log.Warn().
				Int("sni_len", len(row.SNI)).
				Str("sni_prefix", workerIDPrefix(row.SNI, 64)).
				Str("run_id", runID).
				Msg("workerhealth: skipping worker SNI beyond DNS/column limit")
			continue
		}
		cfMed := 0
		if row.Med != nil {
			cfMed = int(*row.Med)
		}
		ratio := 0.0
		if airMed > 0 {
			ratio = float64(cfMed) / float64(airMed)
		}
		// The min-sample gates must count samples that actually measured a
		// latency. N includes failed probes; when every CF sample failed, Med is
		// nil, cfMed is 0 and the ratio would read 0 — a verdict of RoundGood
		// that reopens the breaker and feeds dead Workers back into
		// distribution. Valid counts the median's real contributors; cfTotal
		// carries the failure evidence, so an all-failed cohort is a decisive
		// RoundBad instead of an inconclusive one that the decay would revive.
		kind := Classify(float64(cfMed), row.Valid, row.N, airMed, airValid)
		// Read-decide-write runs under the row lock in one transaction: two
		// runs evaluating the same Worker concurrently used to both read the
		// pre-decision row and the later Save silently overwrote the earlier
		// verdict (reaudit RA-18). The last_evaluated_run_id check inside the
		// same lock makes a replayed run a no-op (reaudit V-WH); the caller's
		// breaker_done checkpoint stays as the outer guard.
		err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			// Ensure the row exists so the FOR UPDATE read below always locks
			// something; a fresh row starts healthy with no dwell clock.
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&model.WorkerHealth{
				WorkerID:  row.SNI,
				State:     string(Healthy),
				UpdatedAt: now,
			}).Error; err != nil {
				return fmt.Errorf("workerhealth: ensure %s: %w", row.SNI, err)
			}
			var cur model.WorkerHealth
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("worker_id = ?", row.SNI).First(&cur).Error; err != nil {
				return fmt.Errorf("workerhealth: load %s: %w", row.SNI, err)
			}
			if cur.LastEvaluatedRunID == runID {
				return nil // this run's verdict already applied
			}
			if cur.LastEvaluatedRunID != "" &&
				uuid.Validate(cur.LastEvaluatedRunID) == nil &&
				uuid.Validate(runID) == nil {
				// Only the LAST evaluated run was remembered, so
				// replaying an older run after a newer one applied
				// its verdict again and repeated the transition.
				// Runs are ordered by submission (completed_at):
				// a verdict older than the last applied one is
				// stale evidence and must not move the breaker.
				// Unknown runs (legacy rows already cleaned up, or
				// synthetic ids) keep the equality-only guard.
				lastAt, err := runCompletedAt(tx, cur.LastEvaluatedRunID)
				if err != nil {
					return fmt.Errorf("workerhealth: load last run: %w", err)
				}
				thisAt, err := runCompletedAt(tx, runID)
				if err != nil {
					return fmt.Errorf("workerhealth: load run: %w", err)
				}
				// Match the latest-run ordering used by node filters:
				// completed_at DESC, then UUID/id DESC for ties.
				if lastAt != nil && thisAt != nil &&
					(lastAt.After(*thisAt) || (lastAt.Equal(*thisAt) && cur.LastEvaluatedRunID > runID)) {
					return nil
				}
			}
			state := State(cur.State)
			// Dwell: a latched non-healthy state may not persist without fresh
			// confirming evidence. When the airport control cohort stays too thin the
			// round is Inconclusive; without a bound that used to freeze degraded/open
			// forever (a shared Worker stayed degraded ~14h).
			dwellExpired := state != Healthy && cur.StateSince != nil && now.Sub(*cur.StateSince) >= InconclusiveDecayTTL
			next, nextBad, nextGood, nextIncon := Next(state, kind, cur.ConsBad, cur.ConsGood, cur.InconclusiveStreak, dwellExpired)
			// A counter or the dwell clock moving is itself a verdict: only skip the
			// write when nothing about the decision changed and StateSince is known.
			// A decisive RoundBad never takes this shortcut: it must reach the
			// StateSince refresh below, or an old Open row (dwell TTL already
			// expired) keeps its stale clock and the next thin inconclusive round
			// rides the TTL into half_open (round 4 P0-1).
			if skipStateWrite(true, cur.StateSince, state, next, kind,
				cur.ConsBad, cur.ConsGood, cur.InconclusiveStreak, nextBad, nextGood, nextIncon) {
				if err := tx.Model(&model.WorkerHealth{}).Where("worker_id = ?", row.SNI).
					Updates(map[string]any{"updated_at": now, "last_evaluated_run_id": runID}).Error; err != nil {
					return fmt.Errorf("workerhealth: refresh timestamp: %w", err)
				}
				return nil
			}
			prevState := cur.State
			cur.State = string(next)
			cur.ConsBad = nextBad
			cur.ConsGood = nextGood
			cur.InconclusiveStreak = nextIncon
			// A decisive RoundBad refreshes the dwell clock too: the 12h TTL must
			// not expire on stale evidence while fresh bad rounds keep arriving.
			cur.StateSince = stateSinceAfter(state, next, kind, cur.StateSince, now)
			switch {
			case next == Open && state != Open:
				cur.OpenedAt = &now
			case next != Open:
				cur.OpenedAt = nil
			}
			cur.UpdatedAt = now
			cur.LastEvaluatedRunID = runID
			reason := fmt.Sprintf("cf_med=%dms air_med=%dms cf_n=%d cf_valid=%d air_n=%d air_valid=%d kind=%s streak=%d ttl=%v", cfMed, airMed, row.N, row.Valid, airN, airValid, kind, nextIncon, dwellExpired)
			// The state row and its history are one decision: write them in the
			// same transaction so a failed history insert cannot leave a state
			// change with no audit trail (round 4 4-10).
			if err := tx.Save(&cur).Error; err != nil {
				return fmt.Errorf("workerhealth: upsert %s: %w", row.SNI, err)
			}
			if err := tx.Create(&model.WorkerHealthHistory{WorkerID: row.SNI, FromState: prevState, ToState: string(next), Reason: reason, CfN: row.N, CfMedEff: cfMed, AirN: airN, AirMedEff: airMed, Ratio: ratio, EntryCount: row.Ents, CreatedAt: now}).Error; err != nil {
				return fmt.Errorf("workerhealth: record transition: %w", err)
			}
			return nil
		})
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			log.Error().
				Err(err).
				Str("worker_id", row.SNI).
				Str("run_id", runID).
				Msg("workerhealth: worker evaluation failed; continuing with next worker")
			workerErr = errors.Join(workerErr, err)
			continue
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return workerErr
}

func workerIDPrefix(s string, limit int) string {
	runes := []rune(s)
	if len(runes) > limit {
		runes = runes[:limit]
	}
	return string(runes)
}

// skipStateWrite reports whether a round left the decision completely
// unchanged, allowing the cheap timestamp-only path.
func skipStateWrite(found bool, stateSince *time.Time, state, next State, kind RoundKind, curBad, curGood, curIncon, nextBad, nextGood, nextIncon int) bool {
	if !found || stateSince == nil || kind == RoundBad {
		return false
	}
	return next == state && nextBad == curBad && nextGood == curGood && nextIncon == curIncon
}

// stateSinceAfter returns the dwell clock for the new state: it restarts when
// the state changes, when a decisive RoundBad arrives (fresh bad evidence must
// reset the clock), or when there was no clock at all.
func stateSinceAfter(state, next State, kind RoundKind, stateSince *time.Time, now time.Time) *time.Time {
	if next != state || kind == RoundBad || stateSince == nil {
		return &now
	}
	return stateSince
}

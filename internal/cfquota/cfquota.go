// Package cfquota answers one question for the rest of the service: is a given
// Cloudflare account currently able to serve requests, or has it spent its
// daily Workers quota?
//
// The answer is deliberately kept out of the node-health domain. A 429 from an
// exhausted account means the account cannot serve right now; it says nothing
// about the node that points at it. Folding that into a node's alive verdict or
// score would punish a healthy node for its owner's traffic, and the damage
// would outlive the outage: rotation schedules dead nodes by time since last
// success, so a quota blip would push the whole fleet to once-a-day probing and
// delay recovery long after the quota reset.
//
// The write side (the GraphQL call that produces the figures) lives with the CF
// handler, which already owned it. This package holds only the shared contract:
// the cache key and the read rule, so distribution and the checker can both ask
// the question without importing the HTTP layer.
package cfquota

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// CacheKey is the configs key holding one account's most recent usage reading.
// The refresh writer and every reader must agree on it; it lives here so they
// cannot drift apart.
func CacheKey(accountID uuid.UUID) string {
	return "cf_usage_" + accountID.String()
}

// entry mirrors what the writer stores: when the figure was fetched, and the
// payload itself.
type entry struct {
	FetchedAt string          `json:"fetched_at"`
	UsageDate string          `json:"usage_date"`
	Payload   json.RawMessage `json:"payload"`
}

// payload is the part of the reading that decides over-quota.
type payload struct {
	TotalToday int64  `json:"total_today"`
	QuotaDaily int64  `json:"quota_daily"`
	AccountTag string `json:"account_tag"`
}

// utcDayStart is 00:00 UTC of the day now falls in. Workers quota resets at
// that boundary, so a reading taken before it cannot describe today.
func utcDayStart(now time.Time) time.Time {
	y, m, d := now.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// parseFetchedAt reads the timestamp the writer stored. Mirrors time.Time's
// default JSON encoding; ok is false when the value is absent or unreadable.
func parseFetchedAt(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	if ts, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return ts, true
	}
	if ts, err := time.Parse(time.RFC3339, s); err == nil {
		return ts, true
	}
	return time.Time{}, false
}

// Exhausted reports the accounts whose daily quota is spent.
//
// An account with no cached reading, an unparsable one, a reading that is not
// from the current UTC day, or a non-positive quota is treated as NOT
// exhausted. The filter only ever removes nodes, so an unknown account must
// keep its nodes in the pool: wrongly hiding a working fleet is worse than
// briefly showing one that is out of quota, and the refresh loop fills the gap
// within one interval anyway.
//
// The day check exists because FetchedAt used to be written and never read:
// once an account was recorded as over quota it stayed filtered indefinitely,
// through the UTC reset and through any length of refresh failure, until
// somebody edited the configs row by hand.
func Exhausted(db *gorm.DB) (map[uuid.UUID]struct{}, error) {
	return exhaustedAt(db, time.Now())
}

type exhaustedState struct {
	Day       string `json:"day"`
	Tag       string `json:"tag"`
	Exhausted bool   `json:"exhausted"`
}

type readings struct {
	exhausted map[uuid.UUID]struct{}
	valid     map[uuid.UUID]exhaustedState
	tags      map[uuid.UUID]string
}

func readReadings(db *gorm.DB, now time.Time) (readings, error) {
	var rows []struct {
		ID         uuid.UUID
		AccountTag string
		Value      *string
	}
	// Joined through cf_accounts so a stale cf_usage_ row for a deleted account
	// cannot keep filtering anything.
	if err := db.Raw(
		"SELECT a.id, a.account_tag, c.value FROM cf_accounts a" +
			" LEFT JOIN configs c ON c.key = 'cf_usage_' || CAST(a.id AS TEXT)" +
			" WHERE a.enabled = true").Scan(&rows).Error; err != nil {
		return readings{}, err
	}
	out := readings{
		exhausted: make(map[uuid.UUID]struct{}),
		valid:     make(map[uuid.UUID]exhaustedState),
		tags:      make(map[uuid.UUID]string),
	}
	today := now.UTC().Format("2006-01-02")
	for _, r := range rows {
		out.tags[r.ID] = r.AccountTag
		if r.Value == nil {
			continue
		}
		var e entry
		if json.Unmarshal([]byte(*r.Value), &e) != nil || len(e.Payload) == 0 {
			continue
		}
		// A reading must describe TODAY: before the UTC boundary it is
		// yesterday's spend, and a timestamp ahead of now (beyond a small
		// clock-skew allowance) is a bad write that must not be republished
		// as today's exhaustion for days (audit C3).
		ts, ok := parseFetchedAt(e.FetchedAt)
		if !ok || ts.After(now.Add(5*time.Minute)) {
			continue
		}
		// R15/A-2: fetched_at alone cannot date the reading — a skew-fast
		// clock stamps it just after UTC midnight for yesterday's total, and
		// once real midnight passes it looks like today's. The writer's
		// usage_date must agree with fetched_at and be today (legacy entries
		// without usage_date fall back to the fetched date), matching the
		// handler read side.
		fetchedDate := ts.UTC().Format("2006-01-02")
		effectiveDate := e.UsageDate
		if effectiveDate == "" {
			effectiveDate = fetchedDate
		} else if effectiveDate != fetchedDate {
			continue
		}
		if effectiveDate != today {
			continue
		}
		var p payload
		if json.Unmarshal(e.Payload, &p) != nil || p.QuotaDaily <= 0 {
			continue
		}
		if p.AccountTag == "" || p.AccountTag != r.AccountTag {
			continue
		}
		exhausted := p.TotalToday >= p.QuotaDaily
		out.valid[r.ID] = exhaustedState{
			Day:       today,
			Tag:       r.AccountTag,
			Exhausted: exhausted,
		}
		if exhausted {
			out.exhausted[r.ID] = struct{}{}
		}
	}
	return out, nil
}

func exhaustedAt(db *gorm.DB, now time.Time) (map[uuid.UUID]struct{}, error) {
	r, err := readReadings(db, now)
	if err != nil {
		return nil, err
	}
	return r.exhausted, nil
}

// IDsKey holds the exhausted account IDs as a plain comma-separated list.
//
// Readers must not parse the usage JSON in SQL: the configs table holds rows
// with empty values, and Postgres is free to evaluate a ::jsonb cast on rows
// the query would never have selected, so a JSON cast there turns one unrelated
// blank config into a failed node query. A plain list has no such failure mode,
// and the refresher republishes it on every cycle.
const IDsKey = "cf_exhausted_ids"

// DayKey holds the UTC date (YYYY-MM-DD) the IDsKey list was published for.
// The list alone carries no validity window: after the UTC midnight reset a
// stale list kept filtering accounts until the next successful publish
// (audit C2). Readers must treat a list whose day is not today as absent —
// unknown is not exhausted.
const DayKey = "cf_exhausted_day"

// StateKey holds the latest valid reading state for each account.
const StateKey = "cf_exhausted_state"

// PublishResult describes the account-set changes committed by the caller.
type PublishResult struct {
	Released []uuid.UUID
	Added    []uuid.UUID
}

// ConfigWriteLock takes the advisory lock that serializes whole-config
// writers: the admin config PUT (which then locks every configs row in
// key order) and PublishExhausted (which writes its cf_* keys in publish
// order). Global order is ConfigWriteLock -> cfquota.publish -> row
// locks. Publish used to take only its own advisory lock and write
// ids -> day -> state against the PUT's day -> ids -> state row order,
// so an interleaving deadlocked and PostgreSQL rolled one side back
// (reaudit3 storage low-3). Taking the config lock first serializes the
// two writers; neither then waits on the other's rows.
func ConfigWriteLock(tx *gorm.DB) error {
	if tx.Dialector.Name() != "postgres" {
		return nil
	}
	return tx.Exec("SELECT pg_advisory_xact_lock(733922, 2)").Error
}

// PublishExhausted publishes and queues recoveries inside the caller's transaction.
// Astra-03: the caller must restore nodes in that same transaction before commit.
func PublishExhausted(tx *gorm.DB) (PublishResult, error) {
	// Config-write lock first (see ConfigWriteLock): it must precede the
	// publish lock and every configs row lock this transaction takes.
	if err := ConfigWriteLock(tx); err != nil {
		return PublishResult{}, err
	}
	// Astra-03: serialize publishers before reading either baseline. Upsert
	// locks alone arrive too late to protect a concurrent release diff.
	if tx.Dialector.Name() == "postgres" {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext('cfquota.publish'))").Error; err != nil {
			return PublishResult{}, err
		}
	}
	now := time.Now()
	readings, err := readReadings(tx, now)
	if err != nil {
		return PublishResult{}, err
	}
	set := readings.exhausted
	previous, err := readPublishedIDs(tx)
	if err != nil {
		return PublishResult{}, err
	}
	var previousDay string
	if err := tx.Raw("SELECT value FROM configs WHERE key = ?", DayKey).Scan(&previousDay).Error; err != nil {
		return PublishResult{}, err
	}
	var storedState string
	if err := tx.Raw("SELECT value FROM configs WHERE key = ?", StateKey).Scan(&storedState).Error; err != nil {
		return PublishResult{}, err
	}
	state := make(map[uuid.UUID]exhaustedState)
	if storedState != "" {
		if err := json.Unmarshal([]byte(storedState), &state); err != nil {
			return PublishResult{}, fmt.Errorf("parse exhausted state: %w", err)
		}
		if state == nil {
			state = make(map[uuid.UUID]exhaustedState)
		}
	}
	day := now.UTC().Format("2006-01-02")
	result := PublishResult{}
	// audit F06: missing readings after a failed refresh are not recovery evidence.
	carried := make(map[uuid.UUID]struct{})
	if strings.TrimSpace(previousDay) == day {
		for id := range previous {
			if _, still := set[id]; still {
				continue
			}
			if _, valid := readings.valid[id]; valid {
				continue
			}
			tag, enabled := readings.tags[id]
			if !enabled {
				continue
			}
			prior, exists := state[id]
			if !exists || (prior.Day == day && prior.Tag == tag && prior.Exhausted) {
				set[id] = struct{}{}
				carried[id] = struct{}{}
			}
		}
	}
	// A-35: additions use the effective previous set. Readers already ignore
	// yesterday's list, so an account republished today is newly filtered.
	for id := range set {
		_, was := previous[id]
		if strings.TrimSpace(previousDay) != day || !was {
			result.Added = append(result.Added, id)
		}
	}
	// Astra-03: releases use the RAW previous list, not the day-gated set.
	// At the first publish after midnight the effective set is empty;
	// diffing against it would permanently lose the quota-reset retest.
	var candidates []uuid.UUID
	for id := range previous {
		if _, still := set[id]; !still {
			candidates = append(candidates, id)
		}
	}
	// F1-14: deterministic chunk boundaries and Released order across
	// runs; map iteration order must not leak into lock acquisition.
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].String() < candidates[j].String()
	})
	if len(candidates) > 0 {
		// D-02: deleted accounts must not revive orphan nodes or enter retest.
		// KEY SHARE keeps an existing account from disappearing before commit.
		query := "SELECT id FROM cf_accounts WHERE id IN ? AND enabled = true ORDER BY id"
		if tx.Dialector.Name() == "postgres" {
			query += " FOR KEY SHARE"
		}
		var existing []struct{ ID uuid.UUID }
		for _, chunk := range chunkUUIDs(candidates, 5000) {
			var batch []struct{ ID uuid.UUID }
			if err := tx.Raw(query, chunk).Scan(&batch).Error; err != nil {
				return PublishResult{}, err
			}
			existing = append(existing, batch...)
		}
		for _, row := range existing {
			result.Released = append(result.Released, row.ID)
		}
	}
	if err := putConfig(tx, IDsKey, formatIDs(set)); err != nil {
		return PublishResult{}, err
	}
	if err := putConfig(tx, DayKey, day); err != nil {
		return PublishResult{}, err
	}
	newState := make(map[uuid.UUID]exhaustedState)
	for id, entry := range state {
		if entry.Day == day {
			if _, enabled := readings.tags[id]; enabled {
				newState[id] = entry
			}
		}
	}
	for id, entry := range readings.valid {
		newState[id] = entry
	}
	for id := range carried {
		newState[id] = exhaustedState{Day: day, Tag: readings.tags[id], Exhausted: true}
	}
	raw, err := json.Marshal(newState)
	if err != nil {
		return PublishResult{}, fmt.Errorf("marshal exhausted state: %w", err)
	}
	if err := putConfig(tx, StateKey, string(raw)); err != nil {
		return PublishResult{}, err
	}
	if err := storeRetest(tx, result.Released); err != nil {
		return PublishResult{}, err
	}
	return result, nil
}

// readPublishedIDs returns the published list exactly as stored, with no
// date validity applied. Publication and the day-gated reader share its parser.
func readPublishedIDs(db *gorm.DB) (map[uuid.UUID]struct{}, error) {
	var stored string
	if err := db.Raw("SELECT value FROM configs WHERE key = ?", IDsKey).Scan(&stored).Error; err != nil {
		return nil, err
	}
	return parseIDs(stored), nil
}

// ExhaustedSet reads back the published list. A missing or blank value yields an
// empty set, which keeps every node in play: the filter may only ever remove
// nodes, so a cold start must not hide the pool. A list published for a
// previous UTC day is likewise empty — the quota it described has reset.
func ExhaustedSet(db *gorm.DB) (map[uuid.UUID]struct{}, error) {
	var day string
	if err := db.Raw("SELECT value FROM configs WHERE key = ?", DayKey).Scan(&day).Error; err != nil {
		return nil, err
	}
	if strings.TrimSpace(day) != time.Now().UTC().Format("2006-01-02") {
		return map[uuid.UUID]struct{}{}, nil
	}
	return readPublishedIDs(db)
}

// RetestKey holds the accounts that just left the exhausted set. Their nodes are
// due for one full probe round regardless of the rotation tier, so recovery is a
// single event instead of an eight-hour trickle: rotation schedules by time
// since last success, and a fleet that sat out an outage has nothing recent to
// schedule on. GetNodes records a claim without removing work; successful
// ordinary submissions consume only the claimed accounts they measured or
// accounts that can no longer be probed (audit B-L10).
const RetestKey = "cf_retest_ids"

// storeRetest queues recoveries so a later refresh cannot replace work
// that has not been picked up yet. The probe query uses membership, not
// counts, so the stored value is the deduplicated union of the current
// queue and the new recoveries (F1-14): the previous concat_ws append
// added a fresh copy on every publish cycle and grew without bound.
// The read-modify-write runs under lockedConfig's row lock; publishers
// are additionally serialized by PublishExhausted's advisory lock, and
// a missing row is created by putConfig's upsert.
// Each enqueue advances the account generation, including when it is already
// queued, so a prior claim cannot consume a later recovery (audit F05).
func storeRetest(db *gorm.DB, ids []uuid.UUID) error {
	if len(ids) == 0 {
		return nil
	}
	current, _, err := lockedConfig(db, RetestKey)
	if err != nil {
		return err
	}
	generationRaw, _, err := lockedConfig(db, RetestGenerationsKey)
	if err != nil {
		return err
	}
	generations := make(map[uuid.UUID]uint64)
	if generationRaw != "" {
		if err := json.Unmarshal([]byte(generationRaw), &generations); err != nil {
			return fmt.Errorf("parse retest generations: %w", err)
		}
		if generations == nil {
			generations = make(map[uuid.UUID]uint64)
		}
	}
	// Lock order queue -> generations -> queued_at (pruneExpiredRetest
	// takes queue -> queued_at; ConsumeRetest claim -> queue ->
	// generations; no cycle).
	queuedRaw, _, err := lockedConfig(db, RetestQueuedAtKey)
	if err != nil {
		return err
	}
	queuedAt := parseQueuedAt(queuedRaw)
	merged := parseIDs(current)
	now := time.Now().Unix()
	for _, id := range ids {
		_, alreadyQueued := merged[id]
		merged[id] = struct{}{}
		// Generations are never deleted or reset: a delayed claim from
		// another tag may still carry an older generation (audit F05).
		generations[id]++
		// The TTL runs from first enqueue, not from the latest recovery:
		// an account that exhausts daily and recovers at UTC midnight is
		// re-enqueued every ~24h, so refreshing the stamp on re-enqueue
		// kept its age permanently under the TTL and a legacy checker
		// that never consumes forced a full retest forever (reaudit3
		// M1). Only a genuinely new queue entry is stamped; an orphan
		// stamp left by a consumed entry does not count, and a missing
		// or future stamp on a queued entry is (re)stamped to now so
		// corrupt/clock-skewed state cannot extend the TTL either.
		if stamp, ok := queuedAt[id]; !alreadyQueued || !ok || stamp <= 0 || stamp > now {
			queuedAt[id] = now
		}
	}
	generationJSON, err := json.Marshal(generations)
	if err != nil {
		return err
	}
	queuedJSON, err := json.Marshal(queuedAt)
	if err != nil {
		return err
	}
	if err := putConfig(db, RetestKey, formatIDs(merged)); err != nil {
		return err
	}
	if err := putConfig(db, RetestGenerationsKey, string(generationJSON)); err != nil {
		return err
	}
	return putConfig(db, RetestQueuedAtKey, string(queuedJSON))
}

// chunkUUIDs splits IDs so callers can bound the parameters in each query.
func chunkUUIDs(ids []uuid.UUID, batchSize int) [][]uuid.UUID {
	if len(ids) == 0 {
		return nil
	}
	if batchSize <= 0 {
		return [][]uuid.UUID{ids}
	}

	var chunks [][]uuid.UUID
	for len(ids) > batchSize {
		chunks = append(chunks, ids[:batchSize])
		ids = ids[batchSize:]
	}
	return append(chunks, ids)
}

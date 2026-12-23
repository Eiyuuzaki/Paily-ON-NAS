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

func exhaustedAt(db *gorm.DB, now time.Time) (map[uuid.UUID]struct{}, error) {
	var rows []struct {
		ID         uuid.UUID
		AccountTag string
		Value      string
	}
	// Joined through cf_accounts so a stale cf_usage_ row for a deleted account
	// cannot keep filtering anything.
	if err := db.Raw(
		"SELECT a.id, a.account_tag, c.value FROM cf_accounts a" +
			" JOIN configs c ON c.key = 'cf_usage_' || CAST(a.id AS TEXT)" +
			" WHERE a.enabled = true").Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]struct{})
	today := now.UTC().Format("2006-01-02")
	for _, r := range rows {
		var e entry
		if json.Unmarshal([]byte(r.Value), &e) != nil || len(e.Payload) == 0 {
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
		if p.TotalToday >= p.QuotaDaily {
			out[r.ID] = struct{}{}
		}
	}
	return out, nil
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

// PublishResult describes the account-set changes committed by the caller.
type PublishResult struct {
	Released []uuid.UUID
	Added    []uuid.UUID
}

// PublishExhausted publishes and queues recoveries inside the caller's transaction.
// Astra-03: the caller must restore nodes in that same transaction before commit.
func PublishExhausted(tx *gorm.DB) (PublishResult, error) {
	// Astra-03: serialize publishers before reading either baseline. Upsert
	// locks alone arrive too late to protect a concurrent release diff.
	if tx.Dialector.Name() == "postgres" {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext('cfquota.publish'))").Error; err != nil {
			return PublishResult{}, err
		}
	}
	now := time.Now()
	set, err := exhaustedAt(tx, now)
	if err != nil {
		return PublishResult{}, err
	}
	previous, err := readPublishedIDs(tx)
	if err != nil {
		return PublishResult{}, err
	}
	var previousDay string
	if err := tx.Raw("SELECT value FROM configs WHERE key = ?", DayKey).Scan(&previousDay).Error; err != nil {
		return PublishResult{}, err
	}
	day := now.UTC().Format("2006-01-02")
	result := PublishResult{}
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
func storeRetest(db *gorm.DB, ids []uuid.UUID) error {
	if len(ids) == 0 {
		return nil
	}
	current, _, err := lockedConfig(db, RetestKey)
	if err != nil {
		return err
	}
	merged := parseIDs(current)
	for _, id := range ids {
		merged[id] = struct{}{}
	}
	return putConfig(db, RetestKey, formatIDs(merged))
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

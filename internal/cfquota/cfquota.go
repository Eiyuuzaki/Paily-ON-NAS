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
	Payload   json.RawMessage `json:"payload"`
}

// payload is the part of the reading that decides over-quota.
type payload struct {
	TotalToday int64 `json:"total_today"`
	QuotaDaily int64 `json:"quota_daily"`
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
	var rows []struct {
		ID    uuid.UUID
		Value string
	}
	// Joined through cf_accounts so a stale cf_usage_ row for a deleted account
	// cannot keep filtering anything.
	if err := db.Raw(
		"SELECT a.id, c.value FROM cf_accounts a" +
			" JOIN configs c ON c.key = 'cf_usage_' || a.id::text" +
			" WHERE a.enabled = true").Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]struct{})
	now := time.Now()
	dayStart := utcDayStart(now)
	for _, r := range rows {
		var e entry
		if json.Unmarshal([]byte(r.Value), &e) != nil || len(e.Payload) == 0 {
			continue
		}
		// A reading must describe TODAY: before the UTC boundary it is
		// yesterday's spend, and a timestamp ahead of now (beyond a small
		// clock-skew allowance) is a bad write that must not be republished
		// as today's exhaustion for days (audit C3).
		if ts, ok := parseFetchedAt(e.FetchedAt); !ok || ts.Before(dayStart) || ts.After(now.Add(5*time.Minute)) {
			continue
		}
		var p payload
		if json.Unmarshal(e.Payload, &p) != nil || p.QuotaDaily <= 0 {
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

// StoreExhausted republishes the exhausted set for SQL readers and reports which
// accounts left it since the previous publish - those are the accounts whose
// quota just reset, and the ones that deserve an immediate full retest.
func StoreExhausted(db *gorm.DB) ([]uuid.UUID, error) {
	// A failed read is not evidence that every account has recovered.
	set, err := Exhausted(db)
	if err != nil {
		return nil, err
	}
	// The release diff reads the RAW previous list, not the day-gated one:
	// at the first publish after midnight the gated set is empty, and the
	// accounts that just reset would lose their retest event.
	previous, err := readPublishedIDs(db)
	if err != nil {
		return nil, err
	}
	var released []uuid.UUID
	for id := range previous {
		if _, still := set[id]; !still {
			released = append(released, id)
		}
	}
	ids := make([]string, 0, len(set))
	for id := range set {
		ids = append(ids, id.String())
	}
	day := time.Now().UTC().Format("2006-01-02")
	err = db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(
			"INSERT INTO configs (key, value, updated_at) VALUES (?, ?, now()) "+
				"ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()",
			IDsKey, strings.Join(ids, ",")).Error; err != nil {
			return err
		}
		return tx.Exec(
			"INSERT INTO configs (key, value, updated_at) VALUES (?, ?, now()) "+
				"ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()",
			DayKey, day).Error
	})
	if err != nil {
		return nil, err
	}
	return released, nil
}

// readPublishedIDs returns the published list exactly as stored, with no
// date validity applied. StoreExhausted's release diff is its only caller.
func readPublishedIDs(db *gorm.DB) (map[uuid.UUID]struct{}, error) {
	var stored string
	if err := db.Raw("SELECT value FROM configs WHERE key = ?", IDsKey).Scan(&stored).Error; err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]struct{})
	for _, part := range strings.Split(stored, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if id, err := uuid.Parse(part); err == nil {
			out[id] = struct{}{}
		}
	}
	return out, nil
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
// schedule on. GetNodes clears the key after using it, which is what makes it
// exactly one round.
const RetestKey = "cf_retest_ids"

// StoreRetest appends recoveries so a later refresh cannot replace work
// that has not been picked up yet. The probe query uses membership, not counts.
func StoreRetest(db *gorm.DB, ids []uuid.UUID) error {
	if len(ids) == 0 {
		return nil
	}
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = id.String()
	}
	return db.Exec(
		"INSERT INTO configs (key, value, updated_at) VALUES (?, ?, now()) "+
			"ON CONFLICT (key) DO UPDATE SET value = concat_ws(',', NULLIF(configs.value,''), EXCLUDED.value), updated_at = now()",
		RetestKey, strings.Join(parts, ",")).Error
}

// A concurrently appended recovery stays queued, even if that repeats a check.
func ClearRetest(db *gorm.DB, snapshot string) error {
	return db.Exec("UPDATE configs SET value = '', updated_at = now() WHERE key = ? AND value = ?", RetestKey, snapshot).Error
}

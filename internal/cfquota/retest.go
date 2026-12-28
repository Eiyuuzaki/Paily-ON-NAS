package cfquota

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
)

// Claim keys are machine state, not operator-editable settings (audit B-L10).
const retestClaimPrefix = "cf_retest_claim_"

// RetestGenerationsKey stores per-account recovery generations (audit F05).
const RetestGenerationsKey = "cf_retest_generations"

// RetestQueuedAtKey stores per-account queue-entry timestamps (unix
// seconds) for the retest queue TTL.
const RetestQueuedAtKey = "cf_retest_queued_at"

// retestQueueTTL bounds how long a recovery may sit in the retest queue
// unconsumed. A checker that never binds deliveries to a run id (legacy
// paily-check) records no claim and consumes nothing (F05), so without a
// TTL its queue entries forced a full retest every round forever, with
// only a Warn log as the signal. 24h is ~12 ordinary check rounds: a
// live checker has retested the account many times over by then, and a
// dead one's accounts fall back to the normal rotation schedule instead
// of clogging the queue. Expiry is logged at Error level.
const retestQueueTTL = 24 * time.Hour

// parseQueuedAt reads the queued-at map. Corruption is salvaged per
// entry: one bad key/value must not discard every other account's stamp
// (which would restamp the whole queue and grant it a fresh TTL). Only
// a top level that is not a JSON object degrades to "no stamps";
// affected entries are restamped, gaining at most one more TTL, rather
// than wedging the queue.
func parseQueuedAt(raw string) map[uuid.UUID]int64 {
	out := make(map[uuid.UUID]int64)
	if raw == "" {
		return out
	}
	var entries map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &entries); err != nil || entries == nil {
		log.Warn().Err(err).Msg("cfquota: retest queued-at state unreadable; restamping queue entries")
		return out
	}
	for key, value := range entries {
		id, err := uuid.Parse(key)
		if err != nil {
			continue
		}
		var stamp int64
		if err := json.Unmarshal(value, &stamp); err != nil {
			continue
		}
		out[id] = stamp
	}
	return out
}

// FilterExpiredRetest drops TTL-expired accounts from a queue snapshot
// before delivery selection, so an expired entry is not delivered one
// last round just because the persisting prune runs at claim time
// (after the snapshot was chosen). Unstamped, invalid and future
// stamps are kept: pruneExpiredRetest stamps/clamps them, and dropping
// on unprovable age would lose work the TTL never judged.
func FilterExpiredRetest(snapshot, queuedAtSnapshot string, now time.Time) string {
	queue := parseIDs(snapshot)
	if len(queue) == 0 {
		return snapshot
	}
	queuedAt := parseQueuedAt(queuedAtSnapshot)
	changed := false
	for id := range queue {
		if stamp, ok := queuedAt[id]; ok && stamp > 0 &&
			now.Sub(time.Unix(stamp, 0)) > retestQueueTTL {
			delete(queue, id)
			changed = true
		}
	}
	if !changed {
		return snapshot
	}
	return formatIDs(queue)
}

// pruneExpiredRetest drops queue entries older than retestQueueTTL and
// stamps entries that have no timestamp yet (queued before the TTL
// existed, or by a binary that did not stamp): those get a full TTL
// from first sighting instead of expiring unseen. Orphan stamps for
// accounts no longer queued are cleaned up in the same pass. Lock
// order is queue -> queued_at, matching storeRetest; it runs in its
// own transaction before any claim write so it never inverts
// ConsumeRetest's claim -> queue order.
func pruneExpiredRetest(db *gorm.DB, now time.Time) error {
	_, err := pruneExpiredRetestIDs(db, now)
	return err
}

// pruneExpiredRetestIDs is pruneExpiredRetest plus the expired account
// set, so ClaimRetest can keep expired entries out of the claim it is
// about to record.
func pruneExpiredRetestIDs(db *gorm.DB, now time.Time) (map[uuid.UUID]struct{}, error) {
	var expiredSet map[uuid.UUID]struct{}
	err := db.Transaction(func(tx *gorm.DB) error {
		current, _, err := lockedConfig(tx, RetestKey)
		if err != nil {
			return err
		}
		queuedRaw, _, err := lockedConfig(tx, RetestQueuedAtKey)
		if err != nil {
			return err
		}
		queue := parseIDs(current)
		queuedAt := parseQueuedAt(queuedRaw)
		changed := false
		var expired []uuid.UUID
		for id := range queue {
			stamp, ok := queuedAt[id]
			if !ok || stamp <= 0 || stamp > now.Unix() {
				// No stamp (pre-TTL entry), a corrupt stamp, or a future
				// stamp from a clock step backwards: (re)stamp to now.
				// A future stamp left alone would keep the entry
				// unexpirable until the wall clock caught up with it.
				queuedAt[id] = now.Unix()
				changed = true
				continue
			}
			if now.Sub(time.Unix(stamp, 0)) > retestQueueTTL {
				expired = append(expired, id)
				delete(queue, id)
				delete(queuedAt, id)
				changed = true
			}
		}
		for id := range queuedAt {
			if _, ok := queue[id]; !ok {
				delete(queuedAt, id)
				changed = true
			}
		}
		if len(expired) > 0 {
			sort.Slice(expired, func(i, j int) bool { return expired[i].String() < expired[j].String() })
			ids := make([]string, len(expired))
			for i, id := range expired {
				ids[i] = id.String()
			}
			log.Error().Strs("accounts", ids).Dur("ttl", retestQueueTTL).
				Msg("cfquota: retest queue entries expired unconsumed and were dropped (checker not binding deliveries? upgrade paily-check)")
			if err := putConfig(tx, RetestKey, formatIDs(queue)); err != nil {
				return err
			}
		}
		if changed {
			raw, err := json.Marshal(queuedAt)
			if err != nil {
				return err
			}
			if err := putConfig(tx, RetestQueuedAtKey, string(raw)); err != nil {
				return err
			}
		}
		if len(expired) > 0 {
			expiredSet = make(map[uuid.UUID]struct{}, len(expired))
			for _, id := range expired {
				expiredSet[id] = struct{}{}
			}
		}
		return nil
	})
	return expiredSet, err
}

// RetestClaimKey isolates the latest ordinary delivery for each checker tag.
func RetestClaimKey(tag string) string {
	if tag == "" {
		tag = "default"
	}
	return retestClaimPrefix + tag
}

func putConfig(db *gorm.DB, key, value string) error {
	// Bind the timestamp from Go so this statement stays dialect-neutral
	// (F1-4); now() exists only in PostgreSQL.
	return db.Exec(
		"INSERT INTO configs (key, value, updated_at) VALUES (?, ?, ?) "+
			"ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at",
		key, value, time.Now()).Error
}

// RetestTargets seeds one entry per snapshot account so accounts with no
// delivered nodes still reach ConsumeRetest (which drops inactive ones and
// keeps active ones). Without the seed they never leave the queue.
func RetestTargets(snapshot string, delivered map[uuid.UUID][]uuid.UUID) map[uuid.UUID][]uuid.UUID {
	targets := make(map[uuid.UUID][]uuid.UUID)
	for accountID := range parseIDs(snapshot) {
		if nodeIDs, ok := delivered[accountID]; ok {
			targets[accountID] = nodeIDs
		} else {
			targets[accountID] = []uuid.UUID{}
		}
	}
	return targets
}

// RetestAccounts parses the queue snapshot used to select a delivery.
func RetestAccounts(snapshot string) map[uuid.UUID]struct{} {
	return parseIDs(snapshot)
}

const retestClaimVersion = 3

type retestClaim struct {
	Version     int                       `json:"v"`
	Run         uuid.UUID                 `json:"run"`
	Targets     map[uuid.UUID][]uuid.UUID `json:"targets"`
	Generations map[uuid.UUID]uint64      `json:"generations,omitempty"`
}

// RetestGenerations parses the per-account recovery generations (audit F05).
func RetestGenerations(snapshot string) map[uuid.UUID]uint64 {
	out := make(map[uuid.UUID]uint64)
	if snapshot == "" {
		return out
	}
	if err := json.Unmarshal([]byte(snapshot), &out); err != nil || out == nil {
		return make(map[uuid.UUID]uint64)
	}
	return out
}

// ClaimRetest records this run's delivery claim under the tag's claim
// key, replacing any older claim; empty target lists from the caller
// are preserved verbatim so a consumed account is not redelivered.
// B-L10: claiming never removes queue entries before results have landed.
func ClaimRetest(db *gorm.DB, tag string, runID uuid.UUID, targets map[uuid.UUID][]uuid.UUID, generations map[uuid.UUID]uint64) error {
	// Every ordinary delivery is a chance to expire queue entries no
	// round has consumed (legacy unbound checkers above all) — also
	// when this round's targets are empty: the snapshot may have been
	// filtered, or the queue may hold entries this delivery did not
	// select, and gating the prune on non-empty targets let those
	// linger until some later non-empty round. Best effort: a prune
	// failure must not block recording a bound claim, whose
	// consumption is the primary drain path.
	if err := pruneExpiredRetest(db, time.Now()); err != nil {
		log.Warn().Err(err).Str("tag", tag).Msg("cfquota: retest queue prune failed; expired entries may linger another round")
	}
	if runID == uuid.Nil {
		// An unbound claim cannot be matched to the POST that is supposed
		// to consume it (F05): recording one would let a later run's
		// results consume this delivery's queue entries, and would
		// overwrite a bound claim still awaiting its own POST. Skip the
		// claim entirely — delivery still happens, the queue stays, and
		// the next bound round re-delivers and consumes normally.
		log.Warn().Str("tag", tag).Msg("cfquota: retest delivery without a run id; not recording an unbound claim (upgrade paily-check to bind deliveries)")
		return nil
	}
	if targets == nil {
		targets = make(map[uuid.UUID][]uuid.UUID)
	}
	claimGenerations := make(map[uuid.UUID]uint64, len(targets))
	for id := range targets {
		claimGenerations[id] = generations[id]
	}
	raw, err := json.Marshal(retestClaim{
		Version:     retestClaimVersion,
		Run:         runID,
		Targets:     targets,
		Generations: claimGenerations,
	})
	if err != nil {
		return err
	}
	return putConfig(db, RetestClaimKey(tag), string(raw))
}

// B-L10: PostgreSQL row locks serialize appends, claims and consumption.
// SQLite tests omit the clause; production uses PostgreSQL.
func lockedConfig(tx *gorm.DB, key string) (string, bool, error) {
	query := "SELECT value FROM configs WHERE key = ?"
	if tx.Dialector.Name() == "postgres" {
		query += " FOR UPDATE"
	}
	var rows []struct{ Value string }
	if err := tx.Raw(query, key).Scan(&rows).Error; err != nil {
		return "", false, err
	}
	if len(rows) == 0 {
		return "", false, nil
	}
	return rows[0].Value, true, nil
}

// ConsumeRetest subtracts only delivered work from the current queue.
// B-L10: observation persistence has already committed; a failure here must
// leave the queue and claim intact so the next round can safely repeat work.
func ConsumeRetest(db *gorm.DB, tag string, runID uuid.UUID, nodeIDs []uuid.UUID) error {
	return db.Transaction(func(tx *gorm.DB) error {
		// F1-4: one Go-bound timestamp for both updates below; now()
		// would fail on SQLite.
		now := time.Now()
		// B-L10: lock the claim first so a concurrent delivery cannot have its
		// replacement claim cleared by this transaction.
		claimKey := RetestClaimKey(tag)
		raw, found, err := lockedConfig(tx, claimKey)
		if err != nil {
			return err
		}
		if !found || raw == "" {
			return nil
		}
		clearClaim := func() error {
			return tx.Exec(
				"UPDATE configs SET value = '', updated_at = ? WHERE key = ?",
				now, claimKey).Error
		}

		var claim retestClaim
		if err := json.Unmarshal([]byte(raw), &claim); err != nil {
			// Legacy CSV claims identify neither a run nor delivered nodes.
			if len(parseIDs(raw)) != 0 {
				return clearClaim()
			}
			return err
		}
		// A stale POST must not clear a newer delivery for the same tag.
		if claim.Version != 2 && claim.Version != retestClaimVersion {
			// A claim no current code can interpret would otherwise
			// sit in configs forever; clear it and leave the queue.
			log.Warn().Str("tag", tag).Int("version", claim.Version).
				Msg("cfquota: clearing retest claim with unknown version")
			return clearClaim()
		}
		if runID == uuid.Nil {
			return nil
		}
		if claim.Run == uuid.Nil {
			// A claim recorded without a run id (legacy checker, or one
			// stored before unbound claims stopped being recorded) cannot
			// be bound to this POST: consuming it would let one run's
			// results clear another delivery's queue entries (F05).
			// Leave queue and claim untouched; the next bound claim
			// replaces it.
			log.Warn().Str("tag", tag).Msg("cfquota: retest claim recorded without a run id; leaving queue unconsumed (upgrade paily-check to bind deliveries)")
			return nil
		} else if claim.Run != runID {
			log.Debug().Str("tag", tag).Msg("cfquota: retest claim run mismatch; leaving queue for the claiming round")
			return nil
		}
		if len(claim.Targets) == 0 {
			return clearClaim()
		}

		current, queued, err := lockedConfig(tx, RetestKey)
		if err != nil {
			return err
		}
		if queued {
			persisted := make(map[uuid.UUID]struct{}, len(nodeIDs))
			for _, id := range nodeIDs {
				persisted[id] = struct{}{}
			}

			// Only claimed accounts are candidates for removal, including
			// when checking for accounts that have since become inactive.
			consumed := make(map[uuid.UUID]struct{}, len(claim.Targets))
			ids := make([]uuid.UUID, 0, len(claim.Targets))
			for id := range claim.Targets {
				consumed[id] = struct{}{}
				ids = append(ids, id)
			}
			var active []struct{ ID uuid.UUID }
			// B-L10: deleted accounts and accounts without unarchived nodes
			// cannot produce a future observation and must not clog the queue.
			for _, chunk := range chunkUUIDs(ids, 5000) {
				var batch []struct{ ID uuid.UUID }
				if err := tx.Raw(
					"SELECT a.id FROM cf_accounts a WHERE a.id IN ? AND a.enabled = true"+
						" AND EXISTS (SELECT 1 FROM nodes n WHERE n.cf_account_id = a.id"+
						" AND n.archived_at IS NULL)", chunk).Scan(&batch).Error; err != nil {
					return err
				}
				active = append(active, batch...)
			}
			for _, row := range active {
				// Empty-target accounts stay queued while active:
				// allRetestTargetsPersisted is false for an empty list.
				// Inactive empty-target accounts remain in consumed and
				// are dropped below.
				if !allRetestTargetsPersisted(claim.Targets[row.ID], persisted) {
					delete(consumed, row.ID)
				}
			}
			generationRaw, generationFound, err := lockedConfig(tx, RetestGenerationsKey)
			if err != nil {
				return err
			}
			currentGenerations := make(map[uuid.UUID]uint64)
			if generationFound && generationRaw != "" {
				if err := json.Unmarshal([]byte(generationRaw), &currentGenerations); err != nil {
					return fmt.Errorf("parse retest generations: %w", err)
				}
				if currentGenerations == nil {
					currentGenerations = make(map[uuid.UUID]uint64)
				}
			}
			for id := range consumed {
				if currentGenerations[id] != claim.Generations[id] {
					delete(consumed, id)
				}
			}
			// Lock order claim -> queue -> generations -> queued_at,
			// matching storeRetest's queue -> generations -> queued_at.
			queuedRaw, _, err := lockedConfig(tx, RetestQueuedAtKey)
			if err != nil {
				return err
			}
			// The current value, not the claim, is the subtraction baseline.
			if err := tx.Exec(
				"UPDATE configs SET value = ?, updated_at = ? WHERE key = ?",
				withoutRetestIDs(current, consumed), now, RetestKey).Error; err != nil {
				return err
			}
			// Drop consumed accounts' stamps in the same transaction
			// instead of leaving orphans for the next prune; a stale
			// stamp must never be inherited by a later re-enqueue.
			queuedAt := parseQueuedAt(queuedRaw)
			stampsChanged := false
			for id := range consumed {
				if _, ok := queuedAt[id]; ok {
					delete(queuedAt, id)
					stampsChanged = true
				}
			}
			if stampsChanged {
				raw, err := json.Marshal(queuedAt)
				if err != nil {
					return err
				}
				if err := putConfig(tx, RetestQueuedAtKey, string(raw)); err != nil {
					return err
				}
			}
		}
		return clearClaim()
	})
}

func allRetestTargetsPersisted(targets []uuid.UUID, persisted map[uuid.UUID]struct{}) bool {
	for _, id := range targets {
		if _, ok := persisted[id]; !ok {
			return false
		}
	}
	return len(targets) != 0
}

func parseIDs(value string) map[uuid.UUID]struct{} {
	out := make(map[uuid.UUID]struct{})
	for _, part := range strings.Split(value, ",") {
		if id, err := uuid.Parse(strings.TrimSpace(part)); err == nil {
			out[id] = struct{}{}
		}
	}
	return out
}

func formatIDs(ids map[uuid.UUID]struct{}) string {
	parts := make([]string, 0, len(ids))
	for id := range ids {
		parts = append(parts, id.String())
	}
	sort.Strings(parts)
	return strings.Join(parts, ",")
}

// withoutRetestIDs preserves accounts appended after the claim and deduplicates
// the retained queue. Queue membership represents work, not an event count.
func withoutRetestIDs(current string, consumed map[uuid.UUID]struct{}) string {
	remaining := parseIDs(current)
	for id := range consumed {
		delete(remaining, id)
	}
	return formatIDs(remaining)
}

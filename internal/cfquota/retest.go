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
			// The current value, not the claim, is the subtraction baseline.
			if err := tx.Exec(
				"UPDATE configs SET value = ?, updated_at = ? WHERE key = ?",
				withoutRetestIDs(current, consumed), now, RetestKey).Error; err != nil {
				return err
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

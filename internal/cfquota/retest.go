package cfquota

import (
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Claim keys are machine state, not operator-editable settings (audit B-L10).
const retestClaimPrefix = "cf_retest_claim_"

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

// ClaimRetest also writes empty snapshots so an older delivery is not reused.
// B-L10: claiming never removes queue entries before results have landed.
func ClaimRetest(db *gorm.DB, tag, snapshot string) error {
	return putConfig(db, RetestClaimKey(tag), snapshot)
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
func ConsumeRetest(db *gorm.DB, tag string, nodeIDs []uuid.UUID) error {
	return db.Transaction(func(tx *gorm.DB) error {
		// F1-4: one Go-bound timestamp for both updates below; now()
		// would fail on SQLite.
		now := time.Now()
		// B-L10: lock the claim first so a concurrent delivery cannot have its
		// replacement claim cleared by this transaction.
		claimKey := RetestClaimKey(tag)
		claim, found, err := lockedConfig(tx, claimKey)
		if err != nil {
			return err
		}
		snapshot := parseIDs(claim)
		if !found || len(snapshot) == 0 {
			return nil
		}
		current, queued, err := lockedConfig(tx, RetestKey)
		if err != nil {
			return err
		}
		if queued {
			involved := make(map[uuid.UUID]struct{})
			if len(nodeIDs) > 0 {
				var rows []struct{ ID uuid.UUID }
				for _, chunk := range chunkUUIDs(nodeIDs, 5000) {
					var batch []struct{ ID uuid.UUID }
					if err := tx.Raw(
						"SELECT DISTINCT cf_account_id AS id FROM nodes"+
							" WHERE id IN ? AND cf_account_id IS NOT NULL",
						chunk).Scan(&batch).Error; err != nil {
						return err
					}
					rows = append(rows, batch...)
				}
				for _, row := range rows {
					involved[row.ID] = struct{}{}
				}
			}
			ids := make([]uuid.UUID, 0, len(snapshot))
			for id := range snapshot {
				ids = append(ids, id)
			}
			var active []struct{ ID uuid.UUID }
			// B-L10: deleted accounts and accounts without unarchived nodes
			// cannot produce a future observation and must not clog the queue.
			for _, chunk := range chunkUUIDs(ids, 5000) {
				var batch []struct{ ID uuid.UUID }
				if err := tx.Raw(
					"SELECT a.id FROM cf_accounts a WHERE a.id IN ?"+
						" AND EXISTS (SELECT 1 FROM nodes n WHERE n.cf_account_id = a.id"+
						" AND n.archived_at IS NULL)", chunk).Scan(&batch).Error; err != nil {
					return err
				}
				active = append(active, batch...)
			}
			for _, row := range active {
				if _, tested := involved[row.ID]; !tested {
					delete(snapshot, row.ID)
				}
			}
			// The current value, not the claim, is the subtraction baseline.
			if err := tx.Exec(
				"UPDATE configs SET value = ?, updated_at = ? WHERE key = ?",
				withoutRetestIDs(current, snapshot), now, RetestKey).Error; err != nil {
				return err
			}
		}
		return tx.Exec(
			"UPDATE configs SET value = '', updated_at = ? WHERE key = ?",
			now, claimKey).Error
	})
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

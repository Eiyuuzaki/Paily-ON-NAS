package db

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	pailyfetchnode "github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
)

// Bump whenever Hash canonicalization changes; stored in configs KV like other internal keys.
const nodeIdentityHashRevision = "r18"
const nodeIdentityHashRevisionConfigKey = "identity_hash_revision"

type nodeHashBackfillRow struct {
	ID            string     `gorm:"column:id"`
	Hash          string     `gorm:"column:hash"`
	Raw           string     `gorm:"column:raw"`
	Archived      *time.Time `gorm:"column:archived_at"`
	Alive         bool       `gorm:"column:alive"`
	UpdatedAt     time.Time  `gorm:"column:updated_at"`
	EverSucceeded bool       `gorm:"column:ever_succeeded"`
	LastSuccessAt *time.Time `gorm:"column:last_success_at"`
}

type nodeHashTombstoneRow struct {
	ID   string `gorm:"column:id"`
	Hash string `gorm:"column:hash"`
	Raw  string `gorm:"column:raw"`
}

type nodeHashBackfillCandidate struct {
	ID            string
	Hash          string
	Archived      *time.Time
	Alive         bool
	UpdatedAt     time.Time
	EverSucceeded bool
	LastSuccessAt *time.Time
}

// backfillNodeIdentityHashes migrates legacy node hashes to the canonical
// paily-fetch identity. Raw JSON is processed within each bounded batch;
// only slim candidates are retained for grouping across batch boundaries.
//
// This pass intentionally recomputes every non-tombstone row from raw, not
// only rows whose hash is empty. Canonical hash revisions (C-04/C-05) are
// therefore applied by the existing migration run without a separate version
// gate; old and new hashes are merged through the same group/tombstone path.
// Renamed hashes are recorded so historical tombstone compensation can follow
// a winner whose hash changed under the revision (R14 C-08).
func backfillNodeIdentityHashes(db *gorm.DB) error {
	const batchSize = 500

	scanned, updated, merged, tombstoned, skipped := 0, 0, 0, 0, 0
	archivedUnsupported := 0
	compensationSkipped := 0
	groups := make(map[string][]nodeHashBackfillCandidate)
	renamedHashes := make(map[string]string)

	var lastID string
	for {
		var batch []nodeHashBackfillRow
		var q *gorm.DB
		if lastID == "" {
			q = db.Raw(
				"SELECT id, hash, raw, archived_at, alive, updated_at, ever_succeeded, last_success_at FROM nodes "+
					"ORDER BY id LIMIT ?",
				batchSize,
			)
		} else {
			q = db.Raw(
				"SELECT id, hash, raw, archived_at, alive, updated_at, ever_succeeded, last_success_at FROM nodes "+
					"WHERE id > ? ORDER BY id LIMIT ?",
				lastID, batchSize,
			)
		}
		if err := q.Scan(&batch).Error; err != nil {
			return fmt.Errorf("read nodes for identity hash backfill: %w", err)
		}
		if len(batch) == 0 {
			break
		}
		lastID = batch[len(batch)-1].ID

		for _, row := range batch {
			if strings.Contains(row.Hash, "#m") {
				continue
			}
			scanned++

			var raw map[string]any
			if err := json.Unmarshal([]byte(row.Raw), &raw); err != nil || raw == nil {
				skipped++
				continue
			}
			// Legacy raw may carry case-variant identity keys the new
			// ingest strips; normalize before judging/hashing and write
			// the canonical form back so downstream never sees aliases.
			if pailyfetchnode.NormalizeIdentityKeys(raw) {
				if encoded, err := json.Marshal(raw); err == nil {
					if err := db.Exec("UPDATE nodes SET raw = ? WHERE id = ?", string(encoded), row.ID).Error; err != nil {
						return fmt.Errorf("normalize node raw identity keys: %w", err)
					}
				}
			}
			// Pre-allowlist rows with built-in types (direct/reject/...)
			// must leave the pool, not just stop arriving (R13/C-01).
			if rawType, _ := raw["type"].(string); rawType != "" && !pailyfetchnode.SupportedProtocol(pailyfetchnode.NormalizeProtocol(rawType)) {
				if row.Archived == nil {
					if err := db.Exec(
						"UPDATE nodes SET archived_at = ?, alive = ? WHERE id = ?",
						time.Now().UTC(), false, row.ID,
					).Error; err != nil {
						return fmt.Errorf("archive unsupported-protocol node: %w", err)
					}
					archivedUnsupported++
				}
				continue
			}
			hash := pailyfetchnode.Hash(raw)
			if hash == "" {
				skipped++
				continue
			}

			// R14 C-08: remember pre-revision hashes so tombstone
			// compensation can find a winner whose hash was rewritten.
			if row.Hash != hash {
				renamedHashes[row.Hash] = hash
			}
			groups[hash] = append(groups[hash], nodeHashBackfillCandidate{
				ID:            row.ID,
				Hash:          row.Hash,
				Archived:      row.Archived,
				Alive:         row.Alive,
				UpdatedAt:     row.UpdatedAt,
				EverSucceeded: row.EverSucceeded,
				LastSuccessAt: row.LastSuccessAt,
			})
		}
	}

	for hash, group := range groups {
		// Winner priority: non-archived, then alive, then most recently
		// updated; already-canonical hash only breaks ties. The winner's
		// hash is rewritten to canonical either way, so preferring the
		// canonical row over a newer or alive one tombstoned the row
		// carrying the fresh state and history.
		winner := 0
		for i := 1; i < len(group); i++ {
			candidate, current := group[i], group[winner]
			candidateActive := candidate.Archived == nil
			currentActive := current.Archived == nil
			if candidateActive != currentActive {
				if candidateActive {
					winner = i
				}
				continue
			}
			if candidate.Alive != current.Alive {
				if candidate.Alive {
					winner = i
				}
				continue
			}
			if !candidate.UpdatedAt.Equal(current.UpdatedAt) {
				if candidate.UpdatedAt.After(current.UpdatedAt) {
					winner = i
				}
				continue
			}
			candidateCanonical := candidate.Hash == hash
			currentCanonical := current.Hash == hash
			if candidateCanonical != currentCanonical && candidateCanonical {
				winner = i
			}
		}

		if len(group) == 1 {
			if group[0].Hash != hash {
				if err := db.Exec(
					"UPDATE nodes SET hash = ? WHERE id = ?",
					hash, group[0].ID,
				).Error; err != nil {
					return fmt.Errorf("update node identity hash: %w", err)
				}
				updated++
			}
			continue
		}

		everSucceeded := false
		var lastSuccessAt *time.Time
		for _, member := range group {
			if member.EverSucceeded {
				everSucceeded = true
			}
			if member.LastSuccessAt != nil && (lastSuccessAt == nil || member.LastSuccessAt.After(*lastSuccessAt)) {
				t := *member.LastSuccessAt
				lastSuccessAt = &t
			}
		}

		merged++
		now := time.Now().UTC()
		err := db.Transaction(func(tx *gorm.DB) error {
			for i, row := range group {
				if i == winner {
					continue
				}

				// Merge the loser's source mappings into the winner before
				// tombstoning it: node_sources is the only attribution
				// record, and archived rows fall out of source views, so
				// without this the winner silently loses the loser's
				// sources. Earliest association time wins on conflict.
				if err := tx.Exec(
					`INSERT INTO node_sources (source_id, node_id, created_at)
					SELECT source_id, ?, created_at
					FROM node_sources
					WHERE node_id = ?
					ON CONFLICT (source_id, node_id) DO UPDATE SET
						created_at = CASE
							WHEN excluded.created_at IS NULL THEN node_sources.created_at
							WHEN node_sources.created_at IS NULL THEN excluded.created_at
							WHEN excluded.created_at < node_sources.created_at THEN excluded.created_at
							ELSE node_sources.created_at
						END`,
					group[winner].ID, row.ID,
				).Error; err != nil {
					return err
				}

				// Drop the loser's mappings now that they live on the
				// winner: a retained mapping would let the liveness
				// revival path resurrect the tombstone on replayed
				// pre-merge observations.
				if err := tx.Exec(
					"DELETE FROM node_sources WHERE node_id = ?",
					row.ID,
				).Error; err != nil {
					return err
				}

				archived := row.Archived
				if archived == nil {
					archived = &now
				}

				// Use the full ID: two losers sharing an 8-char ID prefix would
				// otherwise mint the same tombstone and collide on the unique
				// hash index, failing every subsequent startup (audit F02).
				tombstone := hash + "#m" + row.ID

				if err := tx.Exec(
					"UPDATE nodes SET archived_at = ?, hash = ? WHERE id = ?",
					archived, tombstone, row.ID,
				).Error; err != nil {
					return err
				}
				tombstoned++
			}

			row := group[winner]
			updates := map[string]any{
				"ever_succeeded":  everSucceeded,
				"last_success_at": lastSuccessAt,
			}
			if row.Hash != hash {
				updates["hash"] = hash
				updated++
			}
			if err := tx.Table("nodes").Where("id = ?", row.ID).Updates(updates).Error; err != nil {
				return err
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("merge node identity hash group: %w", err)
		}
	}

	configsExists := db.Migrator().HasTable("configs")
	revisionChanged := false
	if configsExists {
		var storedRevision []string
		if err := db.Raw(
			"SELECT value FROM configs WHERE key = ?",
			nodeIdentityHashRevisionConfigKey,
		).Scan(&storedRevision).Error; err != nil {
			return fmt.Errorf("read node identity hash revision: %w", err)
		}
		stored := ""
		if len(storedRevision) > 0 {
			stored = storedRevision[0]
		}
		revisionChanged = stored != nodeIdentityHashRevision
	}

	if (len(renamedHashes) > 0 || revisionChanged) && db.Migrator().HasTable("fetch_inbox") {
		result := db.Exec(
			"UPDATE fetch_inbox SET admission_json = NULL WHERE processed_at IS NULL AND admission_json IS NOT NULL",
		)
		if result.Error != nil {
			return fmt.Errorf("clear pending fetch inbox admission decisions after node hash rename or revision change: %w", result.Error)
		}
		log.Info().Int64("cleared", result.RowsAffected).
			Msg("db: cleared pending fetch inbox admission decisions after node hash rename or revision change")
	}
	if configsExists && revisionChanged {
		if err := db.Exec(
			`INSERT INTO configs (key, value, description, updated_at) VALUES (?, ?, '', ?)
			ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
			nodeIdentityHashRevisionConfigKey, nodeIdentityHashRevision, time.Now().UTC(),
		).Error; err != nil {
			return fmt.Errorf("write node identity hash revision: %w", err)
		}
	}

	// Compensate tombstones created before source mappings were merged
	// into winners, including tombstones whose base hash predates a
	// canonical hash revision (R14 C-08). Tombstones with no source mappings
	// have nothing to move and are skipped in SQL so every startup does not
	// run winner queries and write transactions per row.
	// Idempotent: once mappings have moved, re-running finds none left to move.
	var tombstones []nodeHashTombstoneRow
	if err := db.Raw(
		"SELECT id, hash, raw FROM nodes WHERE hash LIKE '%#m%' " +
			"AND EXISTS (SELECT 1 FROM node_sources WHERE node_id = nodes.id) ORDER BY id",
	).Scan(&tombstones).Error; err != nil {
		return fmt.Errorf("read tombstones for node source compensation: %w", err)
	}
	for _, tombstone := range tombstones {
		marker := strings.Index(tombstone.Hash, "#m")
		if marker < 0 {
			continue
		}
		base := tombstone.Hash[:marker]
		var raw map[string]any
		canonical := ""
		if err := json.Unmarshal([]byte(tombstone.Raw), &raw); err == nil && raw != nil {
			pailyfetchnode.NormalizeIdentityKeys(raw)
			canonical = pailyfetchnode.Hash(raw)
		}
		var winners []string
		var err error
		if canonical != "" {
			// R16/C-01: raw identity is authoritative; never fall back to
			// the tombstone base when its canonical winner is absent/ambiguous.
			winners, err = activeWinnerIDsByHash(db, canonical)
			if err != nil {
				return fmt.Errorf("find active winner for tombstone %q via raw hash: %w", tombstone.ID, err)
			}
			if len(winners) != 1 {
				compensationSkipped++
				continue
			}
		} else {
			winners, err = activeWinnerIDsByHash(db, base)
			if err != nil {
				return fmt.Errorf("find active winner for tombstone %q: %w", tombstone.ID, err)
			}
			// The winner's stored hash may have been rewritten to the new
			// canonical hash earlier in this run, leaving the tombstone base
			// stale. Retry once with the recorded old-to-canonical mapping
			// (R14 C-08).
			if len(winners) != 1 {
				if mapped, ok := renamedHashes[base]; ok {
					winners, err = activeWinnerIDsByHash(db, mapped)
					if err != nil {
						return fmt.Errorf("find active winner for tombstone %q via renamed hash: %w", tombstone.ID, err)
					}
				}
			}
		}
		if len(winners) != 1 {
			compensationSkipped++
			continue
		}
		if err := db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec(
				`INSERT INTO node_sources (source_id, node_id, created_at)
				SELECT source_id, ?, created_at
				FROM node_sources
				WHERE node_id = ?
				ON CONFLICT (source_id, node_id) DO UPDATE SET
					created_at = CASE
						WHEN excluded.created_at IS NULL THEN node_sources.created_at
						WHEN node_sources.created_at IS NULL THEN excluded.created_at
						WHEN excluded.created_at < node_sources.created_at THEN excluded.created_at
						ELSE node_sources.created_at
					END`,
				winners[0], tombstone.ID,
			).Error; err != nil {
				return err
			}
			return tx.Exec(
				"DELETE FROM node_sources WHERE node_id = ?",
				tombstone.ID,
			).Error
		}); err != nil {
			return fmt.Errorf("compensate node sources for tombstone %q: %w", tombstone.ID, err)
		}
	}

	log.Info().Int("scanned", scanned).Int("updated", updated).
		Int("merged_groups", merged).Int("tombstoned", tombstoned).
		Int("skipped", skipped).Int("archived_unsupported_protocol", archivedUnsupported).Msg("db: node identity hashes backfilled")
	if skipped > 0 {
		log.Warn().Int("skipped", skipped).Msg("db: skipped nodes with invalid identity JSON")
	}
	if compensationSkipped > 0 {
		log.Warn().Int("skipped", compensationSkipped).
			Msg("db: skipped tombstones without exactly one active identity winner")
	}
	return nil
}

func activeWinnerIDsByHash(db *gorm.DB, hash string) ([]string, error) {
	var winners []string
	if err := db.Raw(
		"SELECT id FROM nodes WHERE hash = ? AND archived_at IS NULL",
		hash,
	).Scan(&winners).Error; err != nil {
		return nil, err
	}
	return winners, nil
}

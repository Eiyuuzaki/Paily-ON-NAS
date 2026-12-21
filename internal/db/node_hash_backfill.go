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

type nodeHashBackfillRow struct {
	ID        string     `gorm:"column:id"`
	Hash      string     `gorm:"column:hash"`
	Raw       string     `gorm:"column:raw"`
	Archived  *time.Time `gorm:"column:archived_at"`
	UpdatedAt time.Time  `gorm:"column:updated_at"`
}

type nodeHashBackfillCandidate struct {
	ID        string
	Hash      string
	Archived  *time.Time
	UpdatedAt time.Time
}

// backfillNodeIdentityHashes migrates legacy node hashes to the canonical
// paily-fetch identity. Raw JSON is processed within each bounded batch;
// only slim candidates are retained for grouping across batch boundaries.
func backfillNodeIdentityHashes(db *gorm.DB) error {
	const batchSize = 500

	scanned, updated, merged, tombstoned, skipped := 0, 0, 0, 0, 0
	groups := make(map[string][]nodeHashBackfillCandidate)

	var lastID string
	for {
		var batch []nodeHashBackfillRow
		var q *gorm.DB
		if lastID == "" {
			q = db.Raw(
				"SELECT id, hash, raw, archived_at, updated_at FROM nodes "+
					"ORDER BY id LIMIT ?",
				batchSize,
			)
		} else {
			q = db.Raw(
				"SELECT id, hash, raw, archived_at, updated_at FROM nodes "+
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
			hash := pailyfetchnode.Hash(raw)
			if hash == "" {
				skipped++
				continue
			}

			groups[hash] = append(groups[hash], nodeHashBackfillCandidate{
				ID:        row.ID,
				Hash:      row.Hash,
				Archived:  row.Archived,
				UpdatedAt: row.UpdatedAt,
			})
		}
	}

	for hash, group := range groups {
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

			candidateCanonical := candidate.Hash == hash
			currentCanonical := current.Hash == hash
			if candidateCanonical != currentCanonical {
				if candidateCanonical {
					winner = i
				}
				continue
			}

			if candidate.UpdatedAt.After(current.UpdatedAt) {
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

				archived := row.Archived
				if archived == nil {
					archived = &now
				}

				suffix := row.ID
				if len(suffix) > 8 {
					suffix = suffix[:8]
				}
				tombstone := hash + "#m" + suffix

				if err := tx.Exec(
					"UPDATE nodes SET archived_at = ?, hash = ? WHERE id = ?",
					archived, tombstone, row.ID,
				).Error; err != nil {
					return err
				}
				tombstoned++
			}

			row := group[winner]
			if row.Hash != hash {
				if err := tx.Exec(
					"UPDATE nodes SET hash = ? WHERE id = ?",
					hash, row.ID,
				).Error; err != nil {
					return err
				}
				updated++
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("merge node identity hash group: %w", err)
		}
	}

	log.Info().Int("scanned", scanned).Int("updated", updated).
		Int("merged_groups", merged).Int("tombstoned", tombstoned).
		Int("skipped", skipped).Msg("db: node identity hashes backfilled")
	if skipped > 0 {
		log.Warn().Int("skipped", skipped).Msg("db: skipped nodes with invalid identity JSON")
	}
	return nil
}

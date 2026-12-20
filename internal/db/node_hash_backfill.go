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

// backfillNodeIdentityHashes migrates legacy node hashes to the canonical
// paily-fetch identity. Rows are fully collected in bounded reads before
// grouping, so a collision group cannot be split across batch boundaries.
func backfillNodeIdentityHashes(db *gorm.DB) error {
	const batchSize = 500
	var rows []nodeHashBackfillRow
	var lastID string
	for {
		var batch []nodeHashBackfillRow
		q := db.Raw(
			"SELECT id, hash, raw, archived_at, updated_at FROM nodes "+
				"WHERE id > ? ORDER BY id LIMIT ?", lastID, batchSize,
		)
		if err := q.Scan(&batch).Error; err != nil {
			return fmt.Errorf("read nodes for identity hash backfill: %w", err)
		}
		if len(batch) == 0 {
			break
		}
		rows = append(rows, batch...)
		lastID = batch[len(batch)-1].ID
	}

	scanned, updated, merged, tombstoned, skipped := 0, 0, 0, 0, 0
	groups := make(map[string][]nodeHashBackfillRow)
	for _, row := range rows {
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
		groups[hash] = append(groups[hash], row)
	}

	for hash, group := range groups {
		winner := 0
		for i := 1; i < len(group); i++ {
			if group[winner].Hash != hash &&
				(group[i].Hash == hash || group[i].UpdatedAt.After(group[winner].UpdatedAt)) {
				winner = i
			}
		}
		if len(group) == 1 {
			if group[0].Hash != hash {
				if err := db.Exec("UPDATE nodes SET hash = ? WHERE id = ?", hash, group[0].ID).Error; err != nil {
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
				archived := row.Archived
				if archived == nil {
					archived = &now
				}
				tombstone := hash + "#m" + row.ID[:8]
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
				if err := tx.Exec("UPDATE nodes SET hash = ? WHERE id = ?", hash, row.ID).Error; err != nil {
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

package cfhealth

import (
	"context"
	"strings"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

const assignBatch = 500

// AssignAccounts attributes ownerless nodes to an account using the hosts each
// account declares in NodeHosts.
//
// It runs where the other derived node facts are refreshed (checker PostResults)
// rather than in the ingest path: ingest is the hot path that must never fail on
// a bookkeeping concern, and a node that stays unattributed is exactly today's
// state. It only ever writes NULL owners — a stored assignment is never
// overwritten — so repeated calls converge and a wrong host list cannot corrupt
// nodes that were already attributed. Returns how many rows were attributed.
//
// An account that declares no hosts makes this a no-op: the feature stays inert
// until an operator fills NodeHosts in.
func AssignAccounts(ctx context.Context, db *gorm.DB) (int, error) {
	var accounts []model.CFAccount
	if err := db.WithContext(ctx).Where("enabled = true").Find(&accounts).Error; err != nil {
		return 0, err
	}
	declared := false
	for _, a := range accounts {
		if strings.TrimSpace(a.NodeHosts) != "" {
			declared = true
			break
		}
	}
	if !declared {
		return 0, nil
	}

	var rows []struct {
		ID     uuid.UUID
		Raw    string
		Server string
	}
	if err := db.WithContext(ctx).Model(&model.Node{}).
		Select("id, raw, server").
		Where("archived_at IS NULL AND cf_account_id IS NULL").
		Scan(&rows).Error; err != nil {
		return 0, err
	}

	byAccount := make(map[uuid.UUID][]uuid.UUID, len(accounts))
	for _, r := range rows {
		if id, ok := MatchHost(NodeHost(r.Raw, r.Server), accounts); ok {
			byAccount[id] = append(byAccount[id], r.ID)
		}
	}

	assigned := 0
	for acct, ids := range byAccount {
		for start := 0; start < len(ids); start += assignBatch {
			end := start + assignBatch
			if end > len(ids) {
				end = len(ids)
			}
			res := db.WithContext(ctx).Model(&model.Node{}).
				Where("id IN ? AND cf_account_id IS NULL", ids[start:end]).
				Update("cf_account_id", acct)
			if res.Error != nil {
				return assigned, res.Error
			}
			assigned += int(res.RowsAffected)
		}
	}
	return assigned, nil
}

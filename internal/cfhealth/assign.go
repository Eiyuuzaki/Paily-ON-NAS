package cfhealth

import (
	"context"
	"sort"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// AssignAccounts converges ownership of all unarchived nodes (audit D-21).
// Configuration corrections must repair existing owners, including stale or
// deleted ones. The transaction leaves no unfiltered intermediate state;
// distribution only reads these assignments when rebuilding its cache.
// It returns committed changes, not just previously ownerless assignments.
func AssignAccounts(ctx context.Context, db *gorm.DB) (int, error) {
	changed := 0
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		changed, err = ConvergeAssignmentsTx(tx)
		return err
	})
	if err != nil {
		return 0, err
	}
	return changed, nil
}

// LockAssignmentsTx serializes changes to the account set with every
// ownership convergence. SQLite tests use their normal transaction locking.
func LockAssignmentsTx(tx *gorm.DB) error {
	if tx.Dialector.Name() != "postgres" {
		return nil
	}
	return tx.Exec("SELECT pg_advisory_xact_lock(hashtext('cfhealth.assignments'))").Error
}

// ConvergeAssignmentsTx requires a caller-owned transaction (audit D-21).
// Lock accounts before nodes, as account updates and deletion do. Include
// disabled accounts: ownership must survive so distribution can exclude them.
func ConvergeAssignmentsTx(tx *gorm.DB) (int, error) {
	if err := LockAssignmentsTx(tx); err != nil {
		return 0, err
	}
	// FOR UPDATE, not SHARE (reaudit4 storage M1): the invalidation
	// UPDATE at the end of this transaction writes these same rows.
	// Holding only SHARE while a concurrent StoreHealth UPDATE queues
	// behind it makes the later upgrade queue behind StoreHealth —
	// a lock-upgrade deadlock cycle PG resolves by aborting one side.
	// Taking the write lock up front (accounts are few; the advisory
	// lock already serializes convergers) makes StoreHealth simply
	// wait, after which its version guard discards the stale verdict.
	lock := tx
	if tx.Dialector.Name() == "postgres" {
		lock = lock.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	var accounts []model.CFAccount
	if err := lock.Model(&model.CFAccount{}).
		Select("id, node_hosts").Order("id").Find(&accounts).Error; err != nil {
		return 0, err
	}
	var rows []struct {
		ID          uuid.UUID
		Raw         string
		Server      string
		CFAccountID *uuid.UUID
	}
	if err := tx.Model(&model.Node{}).
		Select("id, raw, server, cf_account_id").
		Where("archived_at IS NULL").
		Order("id").
		Scan(&rows).Error; err != nil {
		return 0, err
	}
	affected := make(map[uuid.UUID]bool)
	changed := 0
	for _, r := range rows {
		var want *uuid.UUID
		if id, ok := MatchHost(NodeHost(r.Raw, r.Server), accounts); ok {
			want = &id
		}
		if (want == nil && r.CFAccountID == nil) ||
			(want != nil && r.CFAccountID != nil && *want == *r.CFAccountID) {
			continue
		}
		q := tx.Model(&model.Node{}).Where("id = ? AND archived_at IS NULL", r.ID)
		// Revalidate the raw/server pair want was computed from (R15/A-6): a
		// concurrent fetch upsert can change the host after the scan, and the
		// advisory lock does not cover node upserts.
		q = q.Where("raw = ? AND server = ?", r.Raw, r.Server)
		// Do not overwrite ownership changed since the scan (audit D-21).
		// PostgreSQL uses a NULL-safe comparison; the SQLite test path uses
		// the equivalent explicit NULL/equality predicates.
		if tx.Dialector.Name() == "postgres" {
			q = q.Where("cf_account_id IS NOT DISTINCT FROM ?", r.CFAccountID)
		} else if r.CFAccountID == nil {
			q = q.Where("cf_account_id IS NULL")
		} else {
			q = q.Where("cf_account_id = ?", *r.CFAccountID)
		}
		res := q.Update("cf_account_id", want)
		if res.Error != nil {
			return 0, res.Error
		}
		if res.RowsAffected > 0 {
			if r.CFAccountID != nil {
				affected[*r.CFAccountID] = true
			}
			if want != nil {
				affected[*want] = true
			}
			changed += int(res.RowsAffected)
		}
	}
	// Invalidate both owners in the same transaction. GORM also advances
	// updated_at, so checks already in flight cannot restore stale health.
	if len(affected) > 0 {
		ids := make([]uuid.UUID, 0, len(affected))
		for id := range affected {
			ids = append(ids, id)
		}
		// Deterministic lock order for the multi-row UPDATE; map
		// iteration order would make row-lock acquisition order (and
		// any residual deadlock surface) vary per run.
		sort.Slice(ids, func(i, j int) bool { return ids[i].String() < ids[j].String() })
		if err := tx.Model(&model.CFAccount{}).Where("id IN ?", ids).
			Updates(map[string]any{"health": Unknown, "last_check_at": nil}).Error; err != nil {
			return 0, err
		}
	}
	return changed, nil
}

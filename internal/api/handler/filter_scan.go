package handler

import (
	"context"
	"errors"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/filter"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

const nodeSummaryColumns = "id, server, protocol, hash, region, region_source, alive, score"

var errScanComplete = errors.New("requested result limit reached")

// FindInBatches advances by primary key. The callback can stop within a batch,
// so previews neither fetch further batches nor evaluate irrelevant rows.
func scanBatches[T any](query *gorm.DB, eval func([]T) error) error {
	var rows []T
	err := query.FindInBatches(&rows, 256, func(_ *gorm.DB, _ int) error { return eval(rows) }).Error
	if errors.Is(err, errScanComplete) {
		return nil
	}
	return err
}

func scanNodes(ctx context.Context, db *gorm.DB, expr string, visit func(model.Node) bool) error {
	columns := nodeSummaryColumns
	if usesField(expr, "Password") {
		columns += ", password"
	}
	if usesField(expr, "RawConfig") {
		columns += ", raw"
	}
	q := db.WithContext(ctx).Select(columns).Where("archived_at IS NULL")
	return scanBatches(q, func(nodes []model.Node) error {
		ids := make([]uuid.UUID, len(nodes))
		for i := range nodes {
			ids[i] = nodes[i].ID
		}
		stream, mappings, latency, err := loadNodeMaps(ctx, db, ids, expr)
		if err != nil {
			return err
		}
		var sources map[string]filter.SourceData
		if usesField(expr, "Sources", "SourcePriority") {
			owners := db.Model(&model.NodeSource{}).Select("source_id").Where("node_id IN ?", ids)
			sources, err = loadFilterSources(ctx, db.Where("id IN (?)", owners), usesField(expr, "Sources"))
			if err != nil {
				return err
			}
		}
		for _, n := range nodes {
			if err := ctx.Err(); err != nil {
				return err
			}
			id := n.ID.String()
			lat, has := latency[id]
			env := handlerNodeEnv(n, mappings[id], sources, lat, has, stream[id])
			keep, err := filter.EvalBool(expr, env)
			if err != nil {
				return expressionError{err}
			}
			if keep && !visit(n) {
				return errScanComplete
			}
		}
		return nil
	})
}

func scanSources(ctx context.Context, db *gorm.DB, expr string, visit func(model.Source) bool) error {
	columns := "id, identifier, info, status, type, origin"
	if usesField(expr, "Priority") {
		columns += ", priority"
	}
	if usesField(expr, "Content") {
		columns += ", content"
	}
	q := db.WithContext(ctx).Select(columns)
	return scanBatches(q, func(rows []model.Source) error {
		for _, s := range rows {
			if err := ctx.Err(); err != nil {
				return err
			}
			keep, err := filter.EvalBool(expr, filter.SourceFilterEnv{
				ID: s.ID.String(), Identifier: s.Identifier, Info: s.Info,
				Content: s.Content, Priority: s.Priority,
				Status: s.Status, Type: s.Type, Origin: s.Origin,
			})
			if err != nil {
				return expressionError{err}
			}
			if keep && !visit(s) {
				return errScanComplete
			}
		}
		return nil
	})
}

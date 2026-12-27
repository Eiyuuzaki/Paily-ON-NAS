// Package sponsor matches sponsor text labels against nodes using the filter engine.
package sponsor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/settings"
	"github.com/Eiyuuzaki/paily-on-nas/internal/filter"
	"github.com/Eiyuuzaki/paily-on-nas/internal/paging"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Service provides sponsor matching and CRUD operations.
type Service struct {
	db *gorm.DB
}

// NewService creates a Service.
func NewService(db *gorm.DB) *Service {
	return &Service{db: db}
}

// Match determines the best matching sponsor text for a node.
// env should be populated with the node's filter fields.
// Sponsors are evaluated in ascending priority order; higher priority wins.
// If no sponsor matches and the default_sponsor_text config is set, it is returned.
//
// Callers that match many nodes in one pass (a cache rebuild matches every node
// per checker tag) should take a Snapshot instead: this method reloads the table
// and the default text on every call.
func (s *Service) Match(ctx context.Context, env filter.NodeFilterEnv) (string, error) {
	m, err := s.Snapshot(ctx)
	if err != nil {
		return "", err
	}
	return m.Match(env), nil
}

// Matcher is a sponsor list loaded once, for matching many nodes against the
// same rules. A rebuild used to call Match per node per tag, so one pass cost
// thousands of identical SELECTs over a table of a handful of rows.
// ErrValidation identifies sponsor input the write endpoints must reject
// with 400 rather than store (B10#8/S7).
var ErrValidation = errors.New("invalid sponsor input")

type Matcher struct {
	rules       []model.Sponsor
	defaultText string

	// invalidRules is computed once per snapshot: a rule whose expression
	// does not compile is warned about once here instead of failing (and
	// recompiling) on every node match.
	validationOnce sync.Once
	invalidRules   map[int]bool

	// runtimeErrSeen bounds runtime eval-error warnings to once per rule
	// per snapshot (R13/D-04); compile-time validation cannot catch
	// value-dependent errors, and per-node warnings flood rebuild logs.
	runtimeErrMu   sync.Mutex
	runtimeErrSeen map[int]bool
}

// Snapshot loads the sponsor rules and the default text once.
func (s *Service) Snapshot(ctx context.Context) (*Matcher, error) {
	m := &Matcher{}
	if err := s.db.WithContext(ctx).Order("priority asc, id asc").Find(&m.rules).Error; err != nil {
		return nil, err
	}
	values, err := settings.Load(ctx, s.db, "default_sponsor_text")
	if err != nil {
		return nil, err
	}
	m.defaultText = values["default_sponsor_text"]
	return m, nil
}

// Match evaluates the snapshot against one node. It performs no I/O.
func (m *Matcher) Match(env filter.NodeFilterEnv) string {
	m.validationOnce.Do(func() {
		m.invalidRules = make(map[int]bool)
		for i, sp := range m.rules {
			if sp.FilterExpr == "" {
				continue
			}
			if err := filter.ValidateBool(sp.FilterExpr, filter.NodeFilterEnv{}); err != nil {
				m.invalidRules[i] = true
				log.Warn().Err(err).Str("sponsor_id", sp.ID.String()).Msg("sponsor: invalid filter expression; rule skipped for this snapshot")
			}
		}
	})
	matched := ""
	// hasMatch separates "matched with empty text" from "no rule matched":
	// only the latter falls back to the default text (audit 10-2).
	hasMatch := false
	for i, sp := range m.rules {
		if sp.FilterExpr == "" || m.invalidRules[i] {
			continue
		}
		ok, err := filter.EvalBool(sp.FilterExpr, env)
		if err != nil {
			m.warnRuntimeErrOnce(i, sp, err)
			continue
		}
		if ok {
			matched = sp.Text
			hasMatch = true
		}
	}
	if !hasMatch {
		return m.defaultText
	}
	return matched
}

// warnRuntimeErrOnce logs a rule's runtime evaluation error at most once
// per snapshot. The rule stays enabled: the error may be env-dependent and
// other nodes may still match it.
func (m *Matcher) warnRuntimeErrOnce(ruleIndex int, sp model.Sponsor, err error) {
	m.runtimeErrMu.Lock()
	if m.runtimeErrSeen == nil {
		m.runtimeErrSeen = make(map[int]bool)
	}
	seen := m.runtimeErrSeen[ruleIndex]
	m.runtimeErrSeen[ruleIndex] = true
	m.runtimeErrMu.Unlock()
	if !seen {
		log.Warn().Err(err).Str("sponsor_id", sp.ID.String()).Msg("sponsor: filter eval error")
	}
}

// validateSponsorExpr rejects an empty or uncompilable filter expression at
// write time, so a typo cannot turn into per-node compile failures and log
// floods at match time (B10#8).
func validateSponsorExpr(expr string) error {
	if strings.TrimSpace(expr) == "" {
		return fmt.Errorf("%w: filter_expr must not be empty", ErrValidation)
	}
	if err := filter.ValidateBool(expr, filter.NodeFilterEnv{}); err != nil {
		return fmt.Errorf("%w: invalid filter_expr: %v", ErrValidation, err)
	}
	return nil
}

// List returns a paginated list of sponsors.
func (s *Service) List(ctx context.Context, page, limit int) ([]model.Sponsor, int64, error) {
	var total int64
	if err := s.db.WithContext(ctx).Model(&model.Sponsor{}).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	// Clamp through the shared helper: page 0 used to produce a negative OFFSET
	// (which both PostgreSQL and SQLite reject), and an enormous page wraps the
	// offset into a negative number.
	page, limit = paging.Normalise(page, limit)
	offset := (page - 1) * limit
	var rows []model.Sponsor
	if err := s.db.WithContext(ctx).Order("priority asc, id asc").Offset(offset).Limit(limit).Find(&rows).Error; err != nil {
		return nil, 0, err
	}
	return rows, total, nil
}

// Create inserts a new sponsor record.
func (s *Service) Create(ctx context.Context, name, text, filterExpr string, priority int) (*model.Sponsor, error) {
	if strings.TrimSpace(name) == "" {
		return nil, fmt.Errorf("%w: name must not be empty", ErrValidation)
	}
	if err := validateSponsorExpr(filterExpr); err != nil {
		return nil, err
	}
	sp := &model.Sponsor{
		ID:         uuid.New(),
		Name:       name,
		Text:       text,
		FilterExpr: filterExpr,
		Priority:   priority,
		CreatedAt:  time.Now(),
		UpdatedAt:  time.Now(),
	}
	if err := s.db.WithContext(ctx).Create(sp).Error; err != nil {
		return nil, err
	}
	return sp, nil
}

// Get returns a sponsor by ID.
func (s *Service) Get(ctx context.Context, id uuid.UUID) (*model.Sponsor, error) {
	var sp model.Sponsor
	if err := s.db.WithContext(ctx).First(&sp, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return &sp, nil
}

// Update partially updates a sponsor. Only non-nil fields are changed — a
// column-level UPDATE of the fields given (P1-H): the old read-modify-Save
// wrote the whole row back and could clobber a concurrent edit.
func (s *Service) Update(ctx context.Context, id uuid.UUID, name, text, filterExpr *string, priority *int) (*model.Sponsor, error) {
	if name != nil && strings.TrimSpace(*name) == "" {
		return nil, fmt.Errorf("%w: name must not be empty", ErrValidation)
	}
	if filterExpr != nil {
		if err := validateSponsorExpr(*filterExpr); err != nil {
			return nil, err
		}
	}
	// Column-level updates only: a full-row Save would let concurrent
	// updates to different fields overwrite each other (audit 10-1). The
	// zero-row check replaces the old existence pre-read.
	fields := map[string]any{"updated_at": time.Now()}
	if name != nil {
		fields["name"] = *name
	}
	if text != nil {
		fields["text"] = *text
	}
	if filterExpr != nil {
		fields["filter_expr"] = *filterExpr
	}
	if priority != nil {
		fields["priority"] = *priority
	}
	// Update and read-back in one transaction under the row lock, so a
	// concurrent delete cannot turn a successful update into
	// ErrRecordNotFound and the response is this write's row.
	var updated *model.Sponsor
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		lock := tx
		if tx.Dialector.Name() == "postgres" {
			lock = lock.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		var current model.Sponsor
		if err := lock.Select("id").Where("id = ?", id).First(&current).Error; err != nil {
			return err
		}
		result := tx.Model(&model.Sponsor{}).Where("id = ?", id).Updates(fields)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		var row model.Sponsor
		if err := tx.Where("id = ?", id).First(&row).Error; err != nil {
			return err
		}
		updated = &row
		return nil
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// Delete removes a sponsor by ID.
func (s *Service) Delete(ctx context.Context, id uuid.UUID) error {
	res := s.db.WithContext(ctx).Delete(&model.Sponsor{}, "id = ?", id)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

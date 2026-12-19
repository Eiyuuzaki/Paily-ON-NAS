// Package sponsor matches sponsor text labels against nodes using the filter engine.
package sponsor

import (
	"context"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/settings"
	"github.com/Eiyuuzaki/paily-on-nas/internal/filter"
	"github.com/Eiyuuzaki/paily-on-nas/internal/paging"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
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
type Matcher struct {
	rules       []model.Sponsor
	defaultText string
}

// Snapshot loads the sponsor rules and the default text once.
func (s *Service) Snapshot(ctx context.Context) (*Matcher, error) {
	m := &Matcher{}
	if err := s.db.WithContext(ctx).Order("priority asc").Find(&m.rules).Error; err != nil {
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
	matched := ""
	for _, sp := range m.rules {
		if sp.FilterExpr == "" {
			continue
		}
		ok, err := filter.EvalBool(sp.FilterExpr, env)
		if err != nil {
			log.Warn().Err(err).Str("sponsor_id", sp.ID.String()).Msg("sponsor: filter eval error")
			continue
		}
		if ok {
			matched = sp.Text
		}
	}
	if matched == "" {
		return m.defaultText
	}
	return matched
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
	if err := s.db.WithContext(ctx).Order("priority asc").Offset(offset).Limit(limit).Find(&rows).Error; err != nil {
		return nil, 0, err
	}
	return rows, total, nil
}

// Create inserts a new sponsor record.
func (s *Service) Create(ctx context.Context, name, text, filterExpr string, priority int) (*model.Sponsor, error) {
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
	if _, err := s.Get(ctx, id); err != nil {
		return nil, err
	}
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
	if err := s.db.WithContext(ctx).Model(&model.Sponsor{}).Where("id = ?", id).Updates(fields).Error; err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

// Delete removes a sponsor by ID.
func (s *Service) Delete(ctx context.Context, id uuid.UUID) error {
	return s.db.WithContext(ctx).Delete(&model.Sponsor{}, "id = ?", id).Error
}

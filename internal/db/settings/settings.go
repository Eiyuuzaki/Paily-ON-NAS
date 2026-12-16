// Package settings reads a bounded set of runtime config keys in one query.
package settings

import (
	"context"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
)

type Values map[string]string

func read(ctx context.Context, db *gorm.DB, keys []string) ([]model.Config, error) {
	var rows []model.Config
	if err := db.WithContext(ctx).Select("key", "value").Where("key IN ?", keys).Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("read runtime settings: %w", err)
	}
	return rows, nil
}

// Load returns an empty snapshot for missing rows, never for a failed query.
func Load(ctx context.Context, db *gorm.DB, keys ...string) (Values, error) {
	rows, err := read(ctx, db, keys)
	if err != nil {
		return nil, err
	}
	values := make(Values, len(rows))
	for _, row := range rows {
		values[row.Key] = row.Value
	}
	return values, nil
}

// Int preserves the historical fallback for missing or malformed tuning knobs.
func (v Values) Int(key string, fallback int) int {
	raw, ok := v[key]
	if !ok {
		return fallback
	}
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		log.Warn().Str("key", key).Msg("invalid integer setting; using default")
		return fallback
	}
	return n
}

// ValidLimit checks conversions used by both the API and database readers.
// Reserve a day for the extra retention buffer added by cleanup.
func ValidLimit(key string, n int) bool {
	if n < 0 {
		return false
	}
	const maxDuration = time.Duration(1<<63 - 1)
	switch {
	case strings.HasSuffix(key, "_days"):
		return int64(n) < int64(maxDuration/(24*time.Hour))
	case strings.HasSuffix(key, "_hours"):
		return int64(n) <= int64(maxDuration/time.Hour)
	case strings.HasSuffix(key, "_minutes"):
		return int64(n) <= int64(maxDuration/time.Minute)
	default:
		return true
	}
}

// Limits is stricter for decisions that can delete data or mark a source dead.
// Missing rows keep the caller's defaults. Never act on a malformed window.
func Limits(ctx context.Context, db *gorm.DB, defaults map[string]int) (map[string]int, error) {
	keys := make([]string, 0, len(defaults))
	for key := range defaults {
		keys = append(keys, key)
	}
	rows, err := read(ctx, db, keys)
	if err != nil {
		return nil, err
	}
	limits := maps.Clone(defaults)
	for _, row := range rows {
		n, err := strconv.Atoi(strings.TrimSpace(row.Value))
		if err != nil || !ValidLimit(row.Key, n) {
			return nil, fmt.Errorf("invalid limit for %q", row.Key)
		}
		limits[row.Key] = n
	}
	return limits, nil
}

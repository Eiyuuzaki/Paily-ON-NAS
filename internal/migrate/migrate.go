// Package migrate provides one-shot SQLite → PostgreSQL migration for the
// configuration tables (sources, configs, sponsors, format_configs).
// Node and check/fetch-history tables are intentionally excluded.
package migrate

import (
	"errors"
	"fmt"
	"os"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/rs/zerolog/log"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

// Run reads and validates all source tables in one read-only SQLite
// snapshot, then migrates the target schema and rows in one transaction.
//
// The source is opened read-only (a mistyped path must fail, not create an
// empty database) and fully read before the target is touched (audit 8-5);
// the reads share one transaction so the four tables come from a single
// snapshot (verify 8-3). The target writes share one transaction so a
// failure cannot leave a half-migrated target (audit 8-4), and config rows
// that would be silently skipped against an already-initialised target
// abort the run instead (verify 8-2).
func Run(srcPath, dstDSN string) error {
	info, err := os.Stat(srcPath)
	if err != nil {
		return fmt.Errorf("stat source sqlite %q: %w", srcPath, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("source sqlite %q is not a regular file", srcPath)
	}
	dsn, err := readOnlyDSN(srcPath)
	if err != nil {
		return fmt.Errorf("source sqlite URI: %w", err)
	}
	srcDB, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		return fmt.Errorf("open source sqlite %q: %w", srcPath, err)
	}
	srcSQL, err := srcDB.DB()
	if err != nil {
		return fmt.Errorf("source sqlite pool: %w", err)
	}
	defer srcSQL.Close()
	srcSQL.SetMaxOpenConns(1)
	srcSQL.SetMaxIdleConns(1)

	var sources []model.Source
	var configs []model.Config
	var sponsors []model.Sponsor
	var formats []model.FormatConfig
	if err := srcDB.Transaction(func(tx *gorm.DB) error {
		for _, name := range []string{"sources", "configs", "sponsors", "format_configs"} {
			if !tx.Migrator().HasTable(name) {
				return fmt.Errorf("required source table %q is missing", name)
			}
		}
		for _, step := range []struct {
			name string
			read func() error
		}{
			{"sources", func() error { return readRows(tx, "sources", &sources) }},
			{"configs", func() error { return readRows(tx, "configs", &configs) }},
			{"sponsors", func() error { return readRows(tx, "sponsors", &sponsors) }},
			{"format_configs", func() error { return readRows(tx, "format_configs", &formats) }},
		} {
			if err := step.read(); err != nil {
				return fmt.Errorf("read %s: %w", step.name, err)
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("source snapshot: %w", err)
	}
	for i := range sources {
		sources[i].ContentHash = model.ContentHashFor(sources[i].Content)
	}
	sources = dedupeSources(sources)

	dstDB, err := gorm.Open(postgres.Open(dstDSN), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		return fmt.Errorf("open target postgres: %w", err)
	}
	dstSQL, err := dstDB.DB()
	if err != nil {
		return fmt.Errorf("target postgres pool: %w", err)
	}
	defer dstSQL.Close()

	steps := []struct {
		name     string
		read     int
		inserted int64
		insert   func(*gorm.DB) (int64, error)
	}{
		{"sources", len(sources), 0, func(tx *gorm.DB) (int64, error) { return insertRows(tx, sources) }},
		{"configs", len(configs), 0, func(tx *gorm.DB) (int64, error) { return insertRows(tx, configs) }},
		{"sponsors", len(sponsors), 0, func(tx *gorm.DB) (int64, error) { return insertRows(tx, sponsors) }},
		{"format_configs", len(formats), 0, func(tx *gorm.DB) (int64, error) { return insertRows(tx, formats) }},
	}
	if err := dstDB.Transaction(func(tx *gorm.DB) error {
		if err := tx.AutoMigrate(
			&model.Source{},
			&model.Config{},
			&model.Sponsor{},
			&model.FormatConfig{},
		); err != nil {
			return fmt.Errorf("target auto migrate: %w", err)
		}
		// Serialize conflict checks with target writers until commit.
		if err := tx.Exec("LOCK TABLE configs, format_configs IN SHARE ROW EXCLUSIVE MODE").Error; err != nil {
			return fmt.Errorf("lock target configuration tables: %w", err)
		}
		if err := checkConflicts(tx, configs, formats); err != nil {
			return err
		}
		for i := range steps {
			inserted, err := steps[i].insert(tx)
			if err != nil {
				return fmt.Errorf("migrate %s: %w", steps[i].name, err)
			}
			steps[i].inserted = inserted
		}
		return nil
	}); err != nil {
		return fmt.Errorf("target transaction: %w", err)
	}
	for _, step := range steps {
		log.Info().
			Str("table", step.name).
			Int("read", step.read).
			Int64("inserted", step.inserted).
			Msg("migrate: table done")
	}
	log.Info().Msg("migration completed successfully")
	return nil
}

// readRows selects only columns present in both the source table and the
// model, so a source database written by an older schema (missing newer
// columns such as sources.content_hash) still reads.
func readRows[T any](src *gorm.DB, tableName string, rows *[]T) error {
	var columns []struct{ Name string }
	if err := src.Raw(fmt.Sprintf("PRAGMA table_info(%q)", tableName)).Scan(&columns).Error; err != nil {
		return fmt.Errorf("inspect source columns: %w", err)
	}
	available := make(map[string]bool, len(columns))
	for _, column := range columns {
		available[column.Name] = true
	}
	stmt := &gorm.Statement{DB: src}
	if err := stmt.Parse(new(T)); err != nil {
		return fmt.Errorf("parse model: %w", err)
	}
	var selected []string
	for _, name := range stmt.Schema.DBNames {
		if available[name] {
			selected = append(selected, name)
		}
	}
	if len(selected) == 0 {
		return fmt.Errorf("source table %q has no model columns", tableName)
	}
	if err := src.Table(tableName).Select(selected).Find(rows).Error; err != nil {
		return fmt.Errorf("read from source: %w", err)
	}
	log.Info().Str("table", tableName).Int("read", len(*rows)).Msg("migrate: table read")
	return nil
}

func insertRows[T any](dst *gorm.DB, rows []T) (int64, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	result := dst.Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(&rows, 100)
	return result.RowsAffected, result.Error
}

// dedupeSources drops later rows sharing a (type, content_hash) identity:
// importing both would strand the duplicate-merge problem in the new
// database and block its unique index (verify V-sources).
func dedupeSources(sources []model.Source) []model.Source {
	seen := make(map[string]struct{}, len(sources))
	kept := sources[:0]
	for _, s := range sources {
		key := s.Type + "\x00" + s.ContentHash
		if _, dup := seen[key]; dup {
			log.Warn().Str("type", s.Type).Str("source_id", s.ID.String()).
				Msg("migrate: dropping duplicate source with identical type+content")
			continue
		}
		seen[key] = struct{}{}
		kept = append(kept, s)
	}
	return kept
}

func checkConflicts(dst *gorm.DB, configs []model.Config, formats []model.FormatConfig) error {
	var existingConfigs []model.Config
	if err := dst.Find(&existingConfigs).Error; err != nil {
		return fmt.Errorf("read target configs: %w", err)
	}
	var existingFormats []model.FormatConfig
	if err := dst.Find(&existingFormats).Error; err != nil {
		return fmt.Errorf("read target format_configs: %w", err)
	}
	return errors.Join(
		conflictError("configs", configConflicts(configs, existingConfigs)),
		conflictError("format_configs", formatConflicts(formats, existingFormats)),
	)
}

package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/checkqueue"
	"github.com/Eiyuuzaki/paily-on-nas/internal/config"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/rs/zerolog/log"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Init opens the database connection and runs AutoMigrate for all models.
func Init(cfg *config.Config) (*gorm.DB, error) {
	// Reject an unknown type instead of falling through to sqlite.
	//
	// The production binary is built with CGO_ENABLED=0, which compiles
	// go-sqlite3 into a stub: every call returns "requires cgo to work". A
	// mistyped database.type ("postgresql", "pg", an empty value) therefore used
	// to surface as a sqlite error from the first query, pointing the operator at
	// a driver the deployment never uses. Naming the accepted values here turns
	// that into one actionable line at startup.
	var dialector gorm.Dialector
	switch cfg.Database.Type {
	case "postgres":
		dialector = postgres.Open(cfg.Database.DSN)
	case "sqlite":
		dialector = sqlite.Open(cfg.Database.DSN)
	default:
		return nil, fmt.Errorf("unsupported database.type %q: use \"postgres\" or \"sqlite\"", cfg.Database.Type)
	}

	db, err := gorm.Open(dialector, &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		return nil, fmt.Errorf("open db: %w", err)
	}

	sqlDB, err := db.DB()
	if err != nil {
		return nil, fmt.Errorf("get sql.DB: %w", err)
	}
	// Any failure below must close the pool — a half-initialised Service
	// otherwise leaks its connections until process exit (P1-H).
	ok := false
	defer func() {
		if !ok {
			_ = sqlDB.Close()
		}
	}()
	maxOpenConns, maxIdleConns, connMaxLifetime := connectionPoolSettings(cfg)
	sqlDB.SetMaxOpenConns(maxOpenConns)
	sqlDB.SetMaxIdleConns(maxIdleConns)
	sqlDB.SetConnMaxLifetime(connMaxLifetime)

	if err := autoMigrate(db); err != nil {
		return nil, fmt.Errorf("auto migrate: %w", err)
	}
	if err := ensureSafeJSONB(db); err != nil {
		return nil, fmt.Errorf("ensure safe jsonb helper: %w", err)
	}

	// Move retired keys before seeding: the seed only inserts missing keys, so a
	// renamed key would otherwise take its default while the operator's tuned
	// value stayed behind under the old name, unread.
	if err := migrateRenamedConfigs(db); err != nil {
		return nil, fmt.Errorf("migrate renamed configs: %w", err)
	}
	if err := seedConfigs(db); err != nil {
		return nil, fmt.Errorf("seed configs: %w", err)
	}
	if err := checkqueue.ImportPending(db); err != nil {
		return nil, fmt.Errorf("migrate urgent queue: %w", err)
	}
	// Notes live in code (model.ConfigDocs) and are copied into the description
	// column here, so a fresh deployment keeps every explanation.
	if err := syncConfigDocs(db); err != nil {
		return nil, fmt.Errorf("sync config docs: %w", err)
	}

	if err := createIndexes(db); err != nil {
		return nil, fmt.Errorf("create indexes: %w", err)
	}

	log.Info().
		Str("type", cfg.Database.Type).
		Int("max_open_conns", maxOpenConns).
		Int("max_idle_conns", maxIdleConns).
		Dur("conn_max_lifetime", connMaxLifetime).
		Msg("database initialised")
	ok = true
	return db, nil
}

func connectionPoolSettings(cfg *config.Config) (maxOpenConns, maxIdleConns int, connMaxLifetime time.Duration) {
	maxOpenConns = cfg.Database.MaxOpenConns
	maxIdleConns = cfg.Database.MaxIdleConns
	if cfg.Database.ConnMaxLifetimeMinutes > 0 {
		connMaxLifetime = time.Duration(cfg.Database.ConnMaxLifetimeMinutes) * time.Minute
	}

	switch cfg.Database.Type {
	case "postgres":
		if maxOpenConns <= 0 {
			maxOpenConns = 6
		}
		if maxIdleConns <= 0 {
			maxIdleConns = 2
		}
		if connMaxLifetime <= 0 {
			connMaxLifetime = 30 * time.Minute
		}
	default: // sqlite
		// Reached only after Init validated the type; kept as a fallback so this
		// helper stays total rather than panicking on an unexpected value.
		if maxOpenConns <= 0 {
			maxOpenConns = 1
		}
		if maxIdleConns <= 0 {
			maxIdleConns = 1
		}
		connMaxLifetime = 0
	}

	if maxIdleConns > maxOpenConns {
		maxIdleConns = maxOpenConns
	}
	return maxOpenConns, maxIdleConns, connMaxLifetime
}

// ensureSafeJSONB installs paily_safe_jsonb(text): a jsonb cast that yields
// NULL instead of aborting the whole statement when a legacy row holds
// malformed JSON. Path-quality queries extract fields from the text
// metadata column; one bad row used to 500 the entire endpoint (audit 7-8).
// Idempotent; Postgres only (the queries using it are Postgres SQL already).
func ensureSafeJSONB(db *gorm.DB) error {
	if db.Dialector.Name() != "postgres" {
		return nil
	}
	return db.Exec(`CREATE OR REPLACE FUNCTION paily_safe_jsonb(t text) RETURNS jsonb
		LANGUAGE plpgsql IMMUTABLE AS $$ BEGIN RETURN t::jsonb; EXCEPTION WHEN others THEN RETURN NULL; END $$`).Error
}

// autoMigrate creates or updates all tables.
func autoMigrate(db *gorm.DB) error {
	return db.AutoMigrate(
		&model.Source{},
		&model.SourceFetchHistory{},
		&model.Node{},
		&model.NodeSource{},
		&model.NodeInitialCheck{},
		&model.NodeDeepCheck{},
		&model.EntryIP{},
		&model.WorkerHealth{},
		&model.WorkerHealthHistory{},
		&model.SourceTrafficStat{},
		&model.SourceTrafficDaily{},
		&model.Sponsor{},
		&model.Config{},
		&model.FormatConfig{},
		&model.CheckerRun{},
		&model.UrgentCheck{},
		&model.CheckWork{},
		&model.FetchInbox{},
		&model.NodeTagScore{},
		&model.NodeTimeHealth{},
		&model.CFAccount{},
	)
}

// renamedConfigs maps retired config keys to their current spelling.
//
// Three keys predated the prefix convention (max_distribute, region_other_max,
// profile_update_interval) and read as unrelated settings next to the dist_*
// family they actually belong to. Renaming them in the seed alone would strand
// the value an operator had already tuned, because seedConfigs only inserts
// keys that are missing — the new key would take the default while the old row
// kept the real value and silently stopped being read.
//
// The migration below copies an existing old value to the new key and then
// deletes the old row, so exactly one source of truth remains.
var renamedConfigs = map[string]string{
	"max_distribute":          "dist_max_nodes",
	"region_other_max":        "dist_region_other_max",
	"profile_update_interval": "dist_profile_update_interval",
}

// migrateRenamedConfigs moves values from retired keys to their new names.
// Safe to run on every startup: a missing old key is a no-op.
func migrateRenamedConfigs(db *gorm.DB) error {
	for oldKey, newKey := range renamedConfigs {
		var oldRow model.Config
		if err := db.Where(model.Config{Key: oldKey}).First(&oldRow).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				continue // no old row: nothing to move
			}
			return fmt.Errorf("read retired config %q: %w", oldKey, err)
		}
		// Only copy when the new key is absent, so a value already written under
		// the new name is never overwritten by a stale legacy row.
		var newRow model.Config
		if err := db.Where(model.Config{Key: newKey}).First(&newRow).Error; err != nil {
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("read renamed config %q: %w", newKey, err)
			}
			if err := db.Create(&model.Config{Key: newKey, Value: oldRow.Value, UpdatedAt: time.Now()}).Error; err != nil {
				return fmt.Errorf("migrate config %q -> %q: %w", oldKey, newKey, err)
			}
		}
		if err := db.Where(model.Config{Key: oldKey}).Delete(&model.Config{}).Error; err != nil {
			return fmt.Errorf("drop retired config %q: %w", oldKey, err)
		}
		log.Info().Str("old", oldKey).Str("new", newKey).Msg("db: migrated renamed config key")
	}
	return nil
}

// syncConfigDocs writes model.ConfigDocs into configs.description.
//
// The notes live in code so a fresh deployment keeps them: seeding inserts the
// defaults, and without this pass every explanation would vanish on the first
// run against an empty database. Only the description column is touched, so an
// operator-tuned value is never overwritten.
func syncConfigDocs(db *gorm.DB) error {
	for key, doc := range model.ConfigDocs {
		if err := db.Model(&model.Config{}).
			Where(model.Config{Key: key}).
			Update("description", doc).Error; err != nil {
			return fmt.Errorf("sync config doc %q: %w", key, err)
		}
	}
	return nil
}

// seedConfigs inserts default config keys if they do not already exist.
func seedConfigs(db *gorm.DB) error {
	now := time.Now()
	for key, value := range model.DefaultConfigs {
		rec := model.Config{Key: key, Value: value, UpdatedAt: now}
		// INSERT ... ON CONFLICT DO NOTHING (portable across sqlite & postgres via GORM)
		result := db.Where(model.Config{Key: key}).FirstOrCreate(&rec)
		if result.Error != nil {
			return fmt.Errorf("seed config key %q: %w", key, result.Error)
		}
	}
	return nil
}

// createIndexes creates composite indexes that AutoMigrate cannot create.
// Safe to call on every startup (IF NOT EXISTS guards).
func createIndexes(db *gorm.DB) error {
	concurrently := ""
	if db.Dialector.Name() == "postgres" {
		concurrently = " CONCURRENTLY"
	}
	indexes := []string{
		fmt.Sprintf(`CREATE INDEX%s IF NOT EXISTS idx_ns_source_node
		     ON node_sources (source_id, node_id)`,
			concurrently),
		fmt.Sprintf(`CREATE INDEX%s IF NOT EXISTS idx_sfh_source_success_time
		     ON source_fetch_histories (source_id, success, fetched_at DESC)`,
			concurrently),
		fmt.Sprintf(`CREATE INDEX%s IF NOT EXISTS idx_nic_node_tag_time
		     ON node_initial_checks (node_id, checker_tag, checked_at DESC)`,
			concurrently),
		fmt.Sprintf(`CREATE INDEX%s IF NOT EXISTS idx_nic_node_time
		     ON node_initial_checks (node_id, checked_at DESC)`,
			concurrently),
		fmt.Sprintf(`CREATE INDEX%s IF NOT EXISTS idx_nic_run_alive
		     ON node_initial_checks (check_run_id, latency_ms)`,
			concurrently),
		fmt.Sprintf(`CREATE INDEX%s IF NOT EXISTS idx_ndc_node_tag_time
		     ON node_deep_checks (node_id, checker_tag, checked_at DESC)`,
			concurrently),
		fmt.Sprintf(`CREATE INDEX%s IF NOT EXISTS idx_ndc_node_time
		     ON node_deep_checks (node_id, checked_at DESC)`,
			concurrently),
		fmt.Sprintf(`CREATE INDEX%s IF NOT EXISTS idx_cr_tag_time
		     ON checker_runs (checker_tag, completed_at DESC)`,
			concurrently),
	}
	for _, sql := range indexes {
		if err := db.Exec(sql).Error; err != nil {
			return fmt.Errorf("create index: %w", err)
		}
	}
	if db.Dialector.Name() == "postgres" {
		type pgIndex struct{ name, ddl string }
		pgIndexes := []pgIndex{
			{"idx_sfh_source_success_only_time", `CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_sfh_source_success_only_time
			     ON source_fetch_histories (source_id, fetched_at DESC)
			     WHERE success = true`},
			{"idx_nic_run_tag_node_alive", `CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_nic_run_tag_node_alive
			     ON node_initial_checks (check_run_id, checker_tag, node_id)
			     WHERE latency_ms != -1`},
			{"idx_nic_checked_at_brin", `CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_nic_checked_at_brin
			     ON node_initial_checks USING BRIN (checked_at)`},
			{"idx_ndc_checked_at_brin", `CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_ndc_checked_at_brin
			     ON node_deep_checks USING BRIN (checked_at)`},
		}
		for _, idx := range pgIndexes {
			if err := db.Exec(idx.ddl).Error; err != nil {
				// A failed or cancelled CONCURRENTLY build leaves the index INVALID,
				// and IF NOT EXISTS then skips it on every later start — the pool
				// would run without that index and nothing would say so. Drop it so
				// the next start rebuilds, and keep serving in the meantime: a
				// missing performance index must not stop the service from starting.
				log.Warn().Err(err).Str("index", idx.name).Msg("db: concurrent index build failed; dropping partial index")
				if dropErr := db.Exec("DROP INDEX CONCURRENTLY IF EXISTS " + idx.name).Error; dropErr != nil {
					log.Warn().Err(dropErr).Str("index", idx.name).Msg("db: could not drop partial index")
				}
				continue
			}
		}
		// A cancelled build can also leave INVALID behind without returning an
		// error here, so verify instead of assuming. Only names this function
		// created are ever dropped.
		ours := make(map[string]struct{}, len(pgIndexes))
		for _, idx := range pgIndexes {
			ours[idx.name] = struct{}{}
		}
		var invalid []string
		if err := db.Raw(`SELECT c.relname FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid WHERE NOT i.indisvalid`).Scan(&invalid).Error; err != nil {
			log.Warn().Err(err).Msg("db: could not verify index validity")
		} else {
			for _, name := range invalid {
				if _, ok := ours[name]; !ok {
					continue
				}
				log.Warn().Str("index", name).Msg("db: index is INVALID; dropping so the next start rebuilds it")
				if dropErr := db.Exec("DROP INDEX CONCURRENTLY IF EXISTS " + name).Error; dropErr != nil {
					log.Warn().Err(dropErr).Str("index", name).Msg("db: could not drop invalid index")
				}
			}
		}
		// Autovacuum tuning needs table ownership. A deployment running as a
		// non-owner must keep working with PostgreSQL's defaults rather than fail
		// to start, so these are advisory.
		pgTableTunings := []string{
			`ALTER TABLE node_initial_checks SET (
				autovacuum_vacuum_scale_factor = 0.005,
				autovacuum_analyze_scale_factor = 0.005,
				autovacuum_vacuum_cost_limit = 1000
			)`,
			`ALTER TABLE node_deep_checks SET (
				autovacuum_vacuum_scale_factor = 0.005,
				autovacuum_analyze_scale_factor = 0.005,
				autovacuum_vacuum_cost_limit = 1000
			)`,
		}
		for _, sql := range pgTableTunings {
			if err := db.Exec(sql).Error; err != nil {
				log.Warn().Err(err).Msg("db: autovacuum tuning skipped (needs table ownership)")
			}
		}
	}
	return nil
}

// SeedFormatConfig inserts the default FormatConfig for formatName when the row
// is missing, and upgrades a never-customized config to the supplied default.
// It is called from main after the format plugins are registered, so that each
// format starts from either its built-in template or its factory default.
func SeedFormatConfig(db *gorm.DB, formatName string, defaultCfg []byte) {
	if len(defaultCfg) == 0 {
		defaultCfg = []byte("{}")
	}
	now := time.Now()

	var row model.FormatConfig
	err := db.Where(model.FormatConfig{FormatName: formatName}).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		if err := db.Create(&model.FormatConfig{
			FormatName: formatName,
			Config:     string(defaultCfg),
			UpdatedAt:  now,
		}).Error; err != nil {
			log.Warn().Err(err).Str("format", formatName).Msg("db: failed to seed format config")
		}
		return
	}
	if err != nil {
		log.Warn().Err(err).Str("format", formatName).Msg("db: format config lookup failed")
		return
	}

	// Preserve configs the administrator has edited; only replace a config that
	// still holds the empty default (no template configured).
	if isEmptyFormatConfig(row.Config) && !isEmptyFormatConfig(string(defaultCfg)) {
		row.Config = string(defaultCfg)
		row.UpdatedAt = now
		if err := db.Save(&row).Error; err != nil {
			log.Warn().Err(err).Str("format", formatName).Msg("db: failed to upgrade default format config")
		}
	}
}

// isEmptyFormatConfig reports whether raw is an empty format config, i.e. "{}"
// or an object whose only field is an empty "template".
func isEmptyFormatConfig(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" {
		return true
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(trimmed), &m); err != nil {
		return false
	}
	if len(m) == 0 {
		return true
	}
	if len(m) == 1 {
		if t, ok := m["template"].(string); ok && strings.TrimSpace(t) == "" {
			return true
		}
	}
	return false
}

package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/checkqueue"
	"github.com/Eiyuuzaki/paily-on-nas/internal/config"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/rs/zerolog/log"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

// Init opens the database connection and runs AutoMigrate for all models.
func Init(cfg *config.Config) (*gorm.DB, error) {
	// Reject an unknown type instead of falling through to sqlite.
	//
	// A mistyped database.type ("postgresql", "pg", an empty value) used to
	// surface as a sqlite error from the first query, pointing the operator
	// at a driver the deployment never uses. Naming the accepted values
	// here turns that into one actionable line at startup. The sqlite
	// driver is the pure-Go glebarez/modernc build, so the CGO_ENABLED=0
	// release binary can really open SQLite (verify 8-8).
	var dialector gorm.Dialector
	switch cfg.Database.Type {
	case "postgres":
		dialector = postgres.Open(cfg.Database.DSN)
	case "sqlite":
		dialector = sqlite.Open(sqliteDSN(cfg.Database.DSN))
	default:
		return nil, fmt.Errorf("unsupported database.type %q: use \"postgres\" or \"sqlite\"", cfg.Database.Type)
	}

	openDB := func(d gorm.Dialector) (*gorm.DB, error) {
		return gorm.Open(d, &gorm.Config{
			// Normalize dialect-specific duplicate key errors so callers can handle
			// PostgreSQL and SQLite conflicts through gorm.ErrDuplicatedKey.
			TranslateError: true,
			Logger:         logger.Default.LogMode(logger.Silent),
		})
	}
	db, err := openDB(dialector)
	if err != nil {
		return nil, fmt.Errorf("open db: %w", err)
	}
	if cfg.Database.Type == "sqlite" {
		// WAL degrade (reaudit5 cross-review L13): on filesystems that
		// cannot host WAL sidecars (some NAS SMB/NFS mounts, read-only
		// directories) the journal_mode(WAL) pragma we add makes every
		// connection fail, and startup died with it. Probe once; if the
		// probe fails and WE added the WAL pragma (the operator did not
		// pin a journal mode), reopen without it — busy_timeout stays,
		// the pool is already clamped to one connection, and a working
		// rollback-journal database beats no database. An operator-pinned
		// journal mode is respected and its failure stays fatal.
		if sqlDB, derr := db.DB(); derr == nil {
			if perr := sqlDB.Ping(); perr != nil && !strings.Contains(cfg.Database.DSN, "journal_mode") {
				log.Warn().Err(perr).Msg("db: sqlite WAL probe failed; degrading to default journal mode")
				_ = sqlDB.Close()
				db, err = openDB(sqlite.Open(sqliteDSNNoWAL(cfg.Database.DSN)))
				if err != nil {
					return nil, fmt.Errorf("open db (no WAL): %w", err)
				}
			}
		}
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

	// account_tag was added nullable by the PR3 AutoMigrate, so pre-existing
	// rows held NULL while the automatic binding's CAS only matched ''. The
	// repair backfills NULL to '', sets DEFAULT '' and enforces NOT NULL on
	// existing databases; a fresh database skips it and AutoMigrate creates
	// the column from the model tag (not null;default:'').
	if err := ensureAccountTagDefault(db); err != nil {
		return nil, fmt.Errorf("ensure cf account_tag default: %w", err)
	}
	if err := autoMigrate(db); err != nil {
		return nil, fmt.Errorf("auto migrate: %w", err)
	}
	// 9-S10: dead-window correctness depends on this backfill; unlike ID
	// widening below, failure must abort startup.
	if err := ensureNodeSourceCreatedAt(db); err != nil {
		return nil, fmt.Errorf("ensure node source created_at: %w", err)
	}
	// PostgreSQL's Migrator.MigrateColumn skips primary-key fields, so
	// AutoMigrate cannot widen the existing worker_health primary key. D-01:
	// attempt the explicit widening but keep startup available if an existing
	// deployment cannot apply it; per-worker error isolation in EvaluateRun
	// and the recovery attempts cap contain the failure until it is fixed.
	if err := ensureWorkerIDColumns(db); err != nil {
		log.Error().Err(err).Msg("db: failed to widen worker ID columns; continuing startup")
	}
	if err := ensureSafeJSONB(db); err != nil {
		return nil, fmt.Errorf("ensure safe jsonb helper: %w", err)
	}
	if err := backfillSourceContentHashes(db); err != nil {
		return nil, fmt.Errorf("backfill source content hashes: %w", err)
	}
	if err := backfillNodeIdentityHashes(db); err != nil {
		return nil, fmt.Errorf("backfill node identity hashes: %w", err)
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

// ensureAccountTagDefault repairs cf_accounts.account_tag rows left NULL by the
// original nullable column and gives the column DEFAULT ”. The automatic
// binding in resolveAccountTag compares account_tag = ” and never matched
// NULL, so a legacy account (observed: D, 2026-12-20) failed every usage
// refresh with "account binding is still empty after automatic bind".
// Idempotent. Runs before AutoMigrate: on a fresh database the table/column
// does not exist yet and is created from the model tag instead.
func ensureAccountTagDefault(db *gorm.DB) error {
	if !db.Migrator().HasTable("cf_accounts") || !db.Migrator().HasColumn(&model.CFAccount{}, "account_tag") {
		return nil
	}
	if err := db.Exec(`UPDATE cf_accounts SET account_tag = '' WHERE account_tag IS NULL`).Error; err != nil {
		return err
	}
	if db.Dialector.Name() != "postgres" {
		return nil // SQLite does not support ALTER COLUMN; tests use fresh schemas.
	}
	if err := db.Exec(`ALTER TABLE cf_accounts ALTER COLUMN account_tag SET DEFAULT ''`).Error; err != nil {
		return err
	}
	// AutoMigrate does not tighten an existing column's nullability, so
	// enforce NOT NULL here after the backfill (idempotent when already set).
	return db.Exec(`ALTER TABLE cf_accounts ALTER COLUMN account_tag SET NOT NULL`).Error
}

// ensureNodeSourceCreatedAt gives legacy associations a fresh window (9-S10).
// NULL covers the newly added nullable column; zero/epoch values cover writes
// that bypassed autoCreateTime. Valid association times must remain unchanged.
func ensureNodeSourceCreatedAt(db *gorm.DB) error {
	return db.Exec(`UPDATE node_sources SET created_at = ? WHERE created_at IS NULL OR created_at <= ?`,
		time.Now(), time.Unix(0, 0).UTC()).Error
}

// sqliteDSN appends the pragmas a plain file-path DSN needs: WAL so
// readers do not block the single writer, and a busy_timeout so a writer
// in another process waits instead of failing with SQLITE_BUSY
// (reaudit5 concurrency L6). Pragmas the operator already set are kept.
func sqliteDSN(dsn string) string { return sqliteDSNWithWAL(dsn, true) }

// sqliteDSNNoWAL is sqliteDSN without the WAL pragma, for the degrade
// path when the filesystem cannot host WAL sidecars (L13).
func sqliteDSNNoWAL(dsn string) string { return sqliteDSNWithWAL(dsn, false) }

func sqliteDSNWithWAL(dsn string, wal bool) string {
	var params []string
	if !strings.Contains(dsn, "busy_timeout") {
		params = append(params, "_pragma=busy_timeout(10000)")
	}
	if wal && !strings.Contains(dsn, "journal_mode") {
		params = append(params, "_pragma=journal_mode(WAL)")
	}
	if len(params) == 0 {
		return dsn
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	return dsn + sep + strings.Join(params, "&")
}

func connectionPoolSettings(cfg *config.Config) (maxOpenConns, maxIdleConns int, connMaxLifetime time.Duration) {
	maxOpenConns = cfg.Database.MaxOpenConns
	maxIdleConns = cfg.Database.MaxIdleConns
	if cfg.Database.ConnMaxLifetimeMinutes > 0 {
		// Clamp before multiplying: an absurd minutes value overflows
		// time.Duration into a negative or tiny positive lifetime
		// (verify 8-7). Ten years is beyond any sane pool lifetime.
		minutes := cfg.Database.ConnMaxLifetimeMinutes
		const maxConnLifetimeMinutes = 60 * 24 * 365 * 10
		if minutes > maxConnLifetimeMinutes {
			minutes = maxConnLifetimeMinutes
		}
		connMaxLifetime = time.Duration(minutes) * time.Minute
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
		// Clamp to one connection even when the config carries the
		// PostgreSQL example values (6/2): following config.example.yaml
		// to sqlite used to keep a 6-connection pool with no busy_timeout,
		// so concurrent writers scattered SQLITE_BUSY across write paths
		// (reaudit5 concurrency L6). One connection serializes writers in
		// the pool instead; sqliteDSN's WAL + busy_timeout cover other
		// processes.
		maxOpenConns = 1
		maxIdleConns = 1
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

// ensureWorkerIDColumns widens the worker SNI columns that AutoMigrate cannot
// update because worker_health.worker_id is a primary key. D-01 is deliberately
// PostgreSQL-only: SQLite does not enforce varchar lengths.
func ensureWorkerIDColumns(db *gorm.DB) error {
	if db.Dialector.Name() != "postgres" {
		return nil
	}

	type columnInfo struct {
		MaxLength *int `gorm:"column:character_maximum_length"`
	}

	var joined error
	for _, table := range []string{"worker_health", "worker_health_history"} {
		var column columnInfo
		if err := db.Raw(`
			SELECT character_maximum_length
			FROM information_schema.columns
			WHERE table_schema = current_schema()
			  AND table_name = ?
			  AND column_name = 'worker_id'`, table).Scan(&column).Error; err != nil {
			joined = errors.Join(joined, fmt.Errorf("inspect %s.worker_id: %w", table, err))
			continue
		}
		if column.MaxLength == nil || *column.MaxLength >= 253 {
			continue
		}

		// These identifiers are compile-time constants. Keep the ALTER text
		// hardcoded rather than interpolating database-derived names.
		var alter string
		switch table {
		case "worker_health":
			alter = `ALTER TABLE worker_health ALTER COLUMN worker_id TYPE varchar(253)`
		case "worker_health_history":
			alter = `ALTER TABLE worker_health_history ALTER COLUMN worker_id TYPE varchar(253)`
		}
		if err := db.Exec(alter).Error; err != nil {
			joined = errors.Join(joined, fmt.Errorf("widen %s.worker_id: %w", table, err))
		}
	}
	return joined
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
	return db.Transaction(func(tx *gorm.DB) error {
		for oldKey, newKey := range renamedConfigs {
			var oldRow model.Config
			if err := tx.Where(model.Config{Key: oldKey}).First(&oldRow).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					continue // no old row: nothing to move
				}
				return fmt.Errorf("read retired config %q: %w", oldKey, err)
			}
			// Conflict-safe insert in one transaction with the delete: a concurrent
			// writer or pre-existing new key is never overwritten, and the old row
			// is only removed once the new key exists.
			if err := tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "key"}},
				DoNothing: true,
			}).Create(&model.Config{Key: newKey, Value: oldRow.Value, UpdatedAt: time.Now()}).Error; err != nil {
				return fmt.Errorf("migrate config %q -> %q: %w", oldKey, newKey, err)
			}
			if err := tx.Where("key = ?", oldKey).Delete(&model.Config{}).Error; err != nil {
				return fmt.Errorf("drop retired config %q: %w", oldKey, err)
			}
			log.Info().Str("old", oldKey).Str("new", newKey).Msg("db: migrated renamed config key")
		}
		return nil
	})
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
	keys := make([]string, 0, len(model.DefaultConfigs))
	for key := range model.DefaultConfigs {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	recs := make([]model.Config, 0, len(keys))
	for _, key := range keys {
		recs = append(recs, model.Config{Key: key, Value: model.DefaultConfigs[key], UpdatedAt: now})
	}
	if len(recs) == 0 {
		return nil
	}
	// One multi-row INSERT ... ON CONFLICT (key) DO NOTHING is atomic per statement:
	// concurrent initializers never race between SELECT and INSERT.
	if err := db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "key"}},
		DoNothing: true,
	}).Create(&recs).Error; err != nil {
		return fmt.Errorf("seed default configs: %w", err)
	}
	return nil
}

// managedIndex is one index this package owns: name and table are the
// identity used to recognise (and only ever drop) our own indexes.
type managedIndex struct{ name, table, ddl string }

func managedIndexes(concurrently string) []managedIndex {
	idx := func(name, table, cols string) managedIndex {
		return managedIndex{name, table, fmt.Sprintf("CREATE INDEX%s IF NOT EXISTS %s\n\t\t     ON %s (%s)", concurrently, name, table, cols)}
	}
	return []managedIndex{
		idx("idx_ns_source_node", "node_sources", "source_id, node_id"),
		idx("idx_sfh_source_success_time", "source_fetch_histories", "source_id, success, fetched_at DESC"),
		idx("idx_nic_node_tag_time", "node_initial_checks", "node_id, checker_tag, checked_at DESC"),
		idx("idx_nic_node_time", "node_initial_checks", "node_id, checked_at DESC"),
		idx("idx_nic_run_alive", "node_initial_checks", "check_run_id, latency_ms"),
		idx("idx_nic_checked_at_id", "node_initial_checks", "checked_at, id"),
		idx("idx_ndc_node_tag_time", "node_deep_checks", "node_id, checker_tag, checked_at DESC"),
		idx("idx_ndc_node_time", "node_deep_checks", "node_id, checked_at DESC"),
		idx("idx_ndc_checked_at_id", "node_deep_checks", "checked_at, id"),
		idx("idx_sfh_fetched_at_id", "source_fetch_histories", "fetched_at, id"),
		idx("idx_cr_tag_time", "checker_runs", "checker_tag, completed_at DESC"),
	}
}

// sourceUniqueIndex is the (type, content_hash) unique index as a managed
// index, so the INVALID patrol covers it like every other index. It used to
// be created after the patrol and outside byName: a cancelled CONCURRENTLY
// build left it INVALID forever and source dedup silently fell back to
// check-then-insert (cross-review M3).
func sourceUniqueIndex(concurrently string) managedIndex {
	return managedIndex{"idx_sources_type_content_hash", "sources",
		fmt.Sprintf("CREATE UNIQUE INDEX%s IF NOT EXISTS idx_sources_type_content_hash ON sources (type, content_hash)", concurrently)}
}

// patrolIndexes returns every index the Postgres INVALID patrol verifies:
// the base set, the Postgres-only appends, and the source unique index.
func patrolIndexes() []managedIndex {
	indexes := managedIndexes(" CONCURRENTLY")
	indexes = append(indexes,
		managedIndex{"idx_sfh_source_success_only_time", "source_fetch_histories", `CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_sfh_source_success_only_time
		     ON source_fetch_histories (source_id, fetched_at DESC)
		     WHERE success = true`},
		managedIndex{"idx_nic_run_tag_node_alive", "node_initial_checks", `CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_nic_run_tag_node_alive
		     ON node_initial_checks (check_run_id, checker_tag, node_id)
		     WHERE latency_ms != -1`},
		managedIndex{"idx_nic_checked_at_brin", "node_initial_checks", `CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_nic_checked_at_brin
		     ON node_initial_checks USING BRIN (checked_at)`},
		managedIndex{"idx_ndc_checked_at_brin", "node_deep_checks", `CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_ndc_checked_at_brin
		     ON node_deep_checks USING BRIN (checked_at)`},
		sourceUniqueIndex(" CONCURRENTLY"),
	)
	return indexes
}

// createIndexes creates composite indexes that AutoMigrate cannot create.
// Safe to call on every startup (IF NOT EXISTS guards).
//
// One lifecycle for every managed index (audit 8-2/8-3): a failed or
// cancelled CONCURRENTLY build leaves an INVALID index that IF NOT EXISTS
// then skips forever, so validity is verified for ALL managed indexes —
// scoped to the current schema and the index's own table, never by bare
// name across schemas — and an invalid one is dropped (schema-qualified)
// and rebuilt in the same start. A missing performance index never blocks
// startup: it is logged and serving continues. The source unique index is
// the exception: if it cannot be rebuilt and no duplicate groups explain
// it, startup fails rather than serve without the dedup constraint.
func createIndexes(db *gorm.DB) error {
	if db.Dialector.Name() != "postgres" {
		for _, ix := range managedIndexes("") {
			if err := db.Exec(ix.ddl).Error; err != nil {
				return fmt.Errorf("create index %s: %w", ix.name, err)
			}
		}
		return ensureSourceUniqueIndex(db, "")
	}

	indexes := patrolIndexes()
	byName := make(map[string]managedIndex, len(indexes))
	for _, ix := range indexes {
		byName[ix.name] = ix
		if ix.name == "idx_sources_type_content_hash" {
			// First creation goes through ensureSourceUniqueIndex below:
			// its duplicate precheck must run before the index exists.
			continue
		}
		if err := db.Exec(ix.ddl).Error; err != nil {
			log.Warn().Err(err).Str("index", ix.name).Msg("db: concurrent index build failed; dropping partial index")
			dropManagedIndex(db, ix.name)
		}
	}

	// The unique index is built before the patrol so an INVALID leftover
	// from a cancelled build is verified (and rebuilt) in the same start.
	if err := ensureSourceUniqueIndex(db, " CONCURRENTLY"); err != nil {
		return err
	}

	// A cancelled build can leave INVALID behind without an error above,
	// so verify instead of assuming.
	var invalid []struct {
		Name   string `gorm:"column:name"`
		Table  string `gorm:"column:table_name"`
		Schema string `gorm:"column:schema_name"`
	}
	if err := db.Raw(`SELECT i.relname AS name, t.relname AS table_name, n.nspname AS schema_name
		FROM pg_index x
		JOIN pg_class i ON i.oid = x.indexrelid
		JOIN pg_class t ON t.oid = x.indrelid
		JOIN pg_namespace n ON n.oid = i.relnamespace
		WHERE NOT x.indisvalid AND n.nspname = current_schema()`).Scan(&invalid).Error; err != nil {
		return fmt.Errorf("verify index validity: %w", err)
	} else {
		for _, inv := range invalid {
			ix, ours := byName[inv.Name]
			if !ours || ix.table != inv.Table {
				continue
			}
			log.Warn().Str("index", inv.Name).Str("table", inv.Table).Msg("db: index is INVALID; dropping and rebuilding")
			if err := db.Exec("DROP INDEX CONCURRENTLY IF EXISTS " + quoteIdent(inv.Schema) + "." + quoteIdent(inv.Name)).Error; err != nil {
				log.Warn().Err(err).Str("index", inv.Name).Msg("db: could not drop invalid index")
				if inv.Name == "idx_sources_type_content_hash" {
					dups, checkErr := hasDuplicateSourceGroups(db)
					if checkErr != nil {
						return checkErr
					}
					if !dups {
						return fmt.Errorf("drop INVALID source unique index: %w", err)
					}
				}
				continue
			}
			if err := db.Exec(ix.ddl).Error; err != nil {
				log.Warn().Err(err).Str("index", ix.name).Msg("db: rebuild of invalid index failed; will retry next start")
				// An INVALID unique index does not enforce uniqueness: if
				// duplicate rows appeared while it was invalid, the rebuild
				// fails here. Dropping it and rerunning
				// ensureSourceUniqueIndex's duplicate precheck reports the
				// rows for merging instead of leaving a permanently INVALID
				// index (cross-review M3). With no duplicates the retry
				// either rebuilds the constraint or fails startup: serving
				// with the unique index silently missing lets a transient
				// fault create the duplicates that then block it forever
				// (R5). Performance indexes stay advisory.
				dropManagedIndex(db, ix.name)
				if ix.name == "idx_sources_type_content_hash" {
					if err := ensureSourceUniqueIndex(db, " CONCURRENTLY"); err != nil {
						return err
					}
				}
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
	return nil
}

func dropManagedIndex(db *gorm.DB, name string) {
	if err := db.Exec("DROP INDEX CONCURRENTLY IF EXISTS " + quoteIdent(name)).Error; err != nil {
		log.Warn().Err(err).Str("index", name).Msg("db: could not drop partial index")
	}
}

// quoteIdent double-quotes a Postgres identifier.
func quoteIdent(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

// backfillSourceContentHashes fills content_hash for rows written before
// the column existed, so the unique index below sees the real dedup keys.
func backfillSourceContentHashes(db *gorm.DB) error {
	for {
		var rows []struct {
			ID      string `gorm:"column:id"`
			Content string `gorm:"column:content"`
		}
		if err := db.Raw("SELECT id, content FROM sources WHERE content_hash = '' LIMIT 500").Scan(&rows).Error; err != nil {
			return fmt.Errorf("read sources for hash backfill: %w", err)
		}
		if len(rows) == 0 {
			return nil
		}
		for _, r := range rows {
			if err := db.Exec("UPDATE sources SET content_hash = ? WHERE id = ?", model.ContentHashFor(r.Content), r.ID).Error; err != nil {
				return fmt.Errorf("backfill source content hash: %w", err)
			}
		}
	}
}

// ensureSourceUniqueIndex installs the (type, content_hash) unique index
// that makes source dedup race-proof (verify V-sources). Pre-existing
// duplicate groups (only possible from the old check-then-insert race)
// block the index: they are reported loudly and the index is skipped
// rather than bricking startup — merging duplicates is an operator call.
func ensureSourceUniqueIndex(db *gorm.DB, concurrently string) error {
	dups, err := hasDuplicateSourceGroups(db)
	if err != nil {
		return err
	}
	if dups {
		log.Error().Msg("db: duplicate (type, content) sources exist; unique index skipped until they are merged")
		return nil
	}
	ix := sourceUniqueIndex(concurrently)
	if err := db.Exec(ix.ddl).Error; err != nil {
		if concurrently != "" {
			dropManagedIndex(db, ix.name)
		}
		return fmt.Errorf("build source unique index: %w", err)
	}
	return nil
}

func hasDuplicateSourceGroups(db *gorm.DB) (bool, error) {
	var dups []struct {
		Type        string `gorm:"column:type"`
		ContentHash string `gorm:"column:content_hash"`
		N           int64  `gorm:"column:n"`
	}
	if err := db.Raw("SELECT type, content_hash, count(*) AS n FROM sources WHERE content_hash <> '' GROUP BY type, content_hash HAVING count(*) > 1").Scan(&dups).Error; err != nil {
		return false, fmt.Errorf("check duplicate sources before unique index: %w", err)
	}
	return len(dups) > 0, nil
}

// SeedFormatConfig inserts the default FormatConfig for formatName when the row
// is missing, and upgrades a never-customized config to the supplied default.
// It is called from main after the format plugins are registered, so that each
// format starts from either its built-in template or its factory default.
func SeedFormatConfig(db *gorm.DB, formatName string, defaultCfg []byte) {
	if formatName == "" {
		// A struct condition with a zero FormatName drops the filter
		// entirely and First would read (and possibly overwrite) another
		// format's row (verify 8-4).
		log.Warn().Msg("db: SeedFormatConfig called with empty format name; skipping")
		return
	}
	if len(defaultCfg) == 0 {
		defaultCfg = []byte("{}")
	}
	now := time.Now()

	var row model.FormatConfig
	err := db.Where("format_name = ?", formatName).First(&row).Error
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

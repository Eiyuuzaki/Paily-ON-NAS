// Package migrate provides one-shot SQLite → PostgreSQL migration for the
// five configuration tables (sources, configs, sponsors, format_configs,
// cf_accounts). Older sources may omit cf_accounts.
// Node and check/fetch-history tables are intentionally excluded.
package migrate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/rs/zerolog/log"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

var migrateTables = []string{"sources", "configs", "sponsors", "format_configs", "cf_accounts"}

// Run reads and validates all source tables in one read-only SQLite
// snapshot, then migrates the target schema and rows in one transaction.
//
// The source is opened read-only (a mistyped path must fail, not create an
// empty database) and fully read before the target is touched (audit 8-5);
// the reads share one transaction so the five configuration tables come
// from a single snapshot (verify 8-3; cf_accounts is optional for older
// sources, audit 8-1). The target writes share one transaction so a failure
// cannot leave a half-migrated target (audit 8-4), and changed configuration
// rows abort rather than being silently skipped (verify 8-2, audit A-21).
func Run(srcPath, dstDSN string) error {
	// A WAL-mode source copied without its -wal sidecar reads as an older
	// snapshot with no error (reaudit5 L5). That state is undetectable
	// from the main file alone, so say it out loud every run; when the
	// sidecar IS present beside the source, SQLite replays it normally.
	if wal, err := os.Stat(srcPath + "-wal"); err == nil && wal.Size() > 0 {
		log.Warn().Str("wal", srcPath+"-wal").
			Msg("migrate: source has a non-empty WAL sidecar; it will be read with the database — if you copied the source, copy -wal/-shm too or checkpoint first")
	} else {
		log.Warn().Msg("migrate: if the source was copied from a WAL-mode database, ensure it was checkpointed or copied with its -wal/-shm sidecars, or this reads a stale snapshot")
	}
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
	var accounts []model.CFAccount
	if err := srcDB.Transaction(func(tx *gorm.DB) error {
		for _, name := range migrateTables {
			if name == "cf_accounts" {
				continue
			}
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
			{"cf_accounts", func() error { return readOptionalRows(tx, "cf_accounts", &accounts) }},
		} {
			if err := step.read(); err != nil {
				return fmt.Errorf("read %s: %w", step.name, err)
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("source snapshot: %w", err)
	}
	// Config-only imports contain neither fetch history nor node mappings.
	// Newly inserted rows need a full observation window on this server.
	importedAt := time.Now()
	for i := range sources {
		sources[i].ContentHash = model.ContentHashFor(sources[i].Content)
		sources[i].ContentChangedAt = &importedAt
	}
	configs = filterMachineConfigs(configs)
	sources, err = dedupeSources(sources)
	if err != nil {
		return err
	}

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

	var skipped map[string][]string
	steps := []struct {
		name     string
		read     int
		inserted int64
		insert   func(*gorm.DB) (int64, error)
	}{
		{"sources", len(sources), 0, func(tx *gorm.DB) (int64, error) {
			return insertRows(tx, filterSkippedRows(sources, skipped["sources"], func(s *model.Source) string { return s.ID.String() }))
		}},
		{"configs", len(configs), 0, func(tx *gorm.DB) (int64, error) { return insertRows(tx, configs) }},
		{"sponsors", len(sponsors), 0, func(tx *gorm.DB) (int64, error) {
			return insertRows(tx, filterSkippedRows(sponsors, skipped["sponsors"], func(s *model.Sponsor) string { return s.ID.String() }))
		}},
		{"format_configs", len(formats), 0, func(tx *gorm.DB) (int64, error) { return insertRows(tx, formats) }},
		{"cf_accounts", len(accounts), 0, func(tx *gorm.DB) (int64, error) {
			return insertRows(tx, filterSkippedRows(accounts, skipped["cf_accounts"], func(a *model.CFAccount) string { return a.ID.String() }))
		}},
	}
	if err := dstDB.Transaction(func(tx *gorm.DB) error {
		if err := tx.AutoMigrate(
			&model.Source{},
			&model.Config{},
			&model.Sponsor{},
			&model.FormatConfig{},
			&model.CFAccount{},
		); err != nil {
			return fmt.Errorf("target auto migrate: %w", err)
		}
		// Serialize conflict checks with target writers until commit.
		if err := tx.Exec("LOCK TABLE sources, configs, sponsors, format_configs, cf_accounts IN SHARE ROW EXCLUSIVE MODE").Error; err != nil {
			return fmt.Errorf("lock target configuration tables: %w", err)
		}
		skipped, err = checkConflicts(tx, sources, configs, sponsors, formats, accounts)
		if err != nil {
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
		if ids := skipped[step.name]; len(ids) > 0 {
			log.Info().
				Str("table", step.name).
				Int("total", len(ids)).
				Strs("ids", ids[:min(len(ids), conflictDisplayLimit)]).
				Msg("migrate: skipped identical rows")
		}
	}
	if len(accounts) > 0 {
		log.Warn().Int("accounts", len(accounts)).
			Msg("migrate: CF token files are not in the database; copy them manually from the source host's token directory (CF_TOKEN_DIR, default /app/tokens; one <uuid>.token file per account)")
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
	if err := normalizeMissingDefaults(stmt, available, rows); err != nil {
		return fmt.Errorf("normalize missing column defaults: %w", err)
	}
	log.Info().Str("table", tableName).Int("read", len(*rows)).Msg("migrate: table read")
	return nil
}

// normalizeMissingDefaults fills model defaults for columns the source
// table does not have, and for present string columns whose value is empty
// (a NULL origin/status/role in an old table reads back as ""). Without it
// the first insert stores the target's default while the in-memory row
// keeps the zero value, and an identical re-run then reports a phantom
// conflict (audit A9, F12). An explicit non-default value is untouched.
func normalizeMissingDefaults[T any](stmt *gorm.Statement, available map[string]bool, rows *[]T) error {
	ctx := stmt.Context
	if ctx == nil {
		ctx = context.Background()
	}
	for _, field := range stmt.Schema.Fields {
		if field.DefaultValue == "" {
			continue
		}
		value, ok := defaultFieldValue(field.FieldType, field.DefaultValue)
		if !ok {
			continue
		}
		present := available[field.DBName]
		// Only empty strings are normalized in a present column: an
		// explicit 0/false is a real value, but "" for a defaulted
		// enum-like string (origin, status, role, health) means unset.
		if present && (field.FieldType.Kind() != reflect.String || value.String() == "") {
			continue
		}
		for i := range *rows {
			row := reflect.ValueOf(&(*rows)[i]).Elem()
			if present {
				current, _ := field.ValueOf(ctx, row)
				if s, isStr := current.(string); !isStr || s != "" {
					continue
				}
			}
			if err := field.Set(ctx, row, value.Interface()); err != nil {
				return fmt.Errorf("set default for field %q: %w", field.Name, err)
			}
		}
	}
	return nil
}

func defaultFieldValue(fieldType reflect.Type, value string) (reflect.Value, bool) {
	if fieldType.Kind() == reflect.Ptr {
		inner, ok := defaultFieldValue(fieldType.Elem(), value)
		if !ok {
			return reflect.Value{}, false
		}
		ptr := reflect.New(fieldType.Elem())
		ptr.Elem().Set(inner)
		return ptr, true
	}
	result := reflect.New(fieldType).Elem()
	switch fieldType.Kind() {
	case reflect.String:
		// An SQL-expression default (now(), gen_random_uuid()) is not a
		// literal value; storing its text would corrupt the row.
		if strings.Contains(value, "(") {
			return reflect.Value{}, false
		}
		result.SetString(value)
	case reflect.Bool:
		parsed, err := strconv.ParseBool(value)
		if err != nil {
			return reflect.Value{}, false
		}
		result.SetBool(parsed)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		parsed, err := strconv.ParseInt(value, 10, fieldType.Bits())
		if err != nil {
			return reflect.Value{}, false
		}
		result.SetInt(parsed)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		parsed, err := strconv.ParseUint(value, 10, fieldType.Bits())
		if err != nil {
			return reflect.Value{}, false
		}
		result.SetUint(parsed)
	case reflect.Float32, reflect.Float64:
		parsed, err := strconv.ParseFloat(value, fieldType.Bits())
		if err != nil {
			return reflect.Value{}, false
		}
		result.SetFloat(parsed)
	default:
		return reflect.Value{}, false
	}
	return result, true
}

// readOptionalRows permits older source schemas without CF accounts (audit
// 8-1); missing required tables are still rejected before reading.
func readOptionalRows[T any](src *gorm.DB, tableName string, rows *[]T) error {
	if !src.Migrator().HasTable(tableName) {
		*rows = nil
		log.Info().Str("table", tableName).Msg("migrate: optional source table absent; skipping")
		return nil
	}
	return readRows(src, tableName, rows)
}

// filterSkippedRows drops source rows that checkConflicts marked as skipped.
// skipped entries for sources, sponsors and cf_accounts are source primary-key
// UUID strings (see conflicts.go); cross-ID equivalents share neither PK nor
// content, so OnConflict DoNothing alone cannot stop them duplicating the target.
func filterSkippedRows[T any](rows []T, skippedIDs []string, idOf func(*T) string) []T {
	if len(skippedIDs) == 0 {
		return rows
	}
	skip := make(map[string]struct{}, len(skippedIDs))
	for _, id := range skippedIDs {
		skip[id] = struct{}{}
	}
	kept := make([]T, 0, len(rows))
	for i := range rows {
		if _, ok := skip[idOf(&rows[i])]; !ok {
			kept = append(kept, rows[i])
		}
	}
	return kept
}

func insertRows[T any](dst *gorm.DB, rows []T) (int64, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	stmt := &gorm.Statement{DB: dst}
	if err := stmt.Parse(new(T)); err != nil {
		return 0, err
	}
	// Select every model column so GORM does not replace existing source
	// zero values with model defaults during insertion (R9-01).
	result := dst.Select(stmt.Schema.DBNames).
		Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(&rows, 100)
	return result.RowsAffected, result.Error
}

// dedupeSources drops rows that share a (type, content_hash) identity AND
// every non-identity field: importing both would strand the
// duplicate-merge problem in the new database and block its unique index
// (verify V-sources). Rows whose configuration differs cannot be merged
// by guessing — keeping whichever the read order returned first silently
// discarded the other's priority/ignore-dead/origin settings — so the
// migration stops and names the conflict for the operator to resolve.
func dedupeSources(sources []model.Source) ([]model.Source, error) {
	groups := make(map[string][]model.Source, len(sources))
	for _, s := range sources {
		key := s.Type + "\x00" + s.ContentHash
		groups[key] = append(groups[key], s)
	}

	kept := make([]model.Source, 0, len(groups))
	for _, group := range groups {
		slices.SortFunc(group, func(a, b model.Source) int {
			return strings.Compare(a.ID.String(), b.ID.String())
		})
		first := group[0]
		for _, duplicate := range group[1:] {
			var fields []string
			if first.Identifier != duplicate.Identifier {
				fields = append(fields, "Identifier")
			}
			if first.Info != duplicate.Info {
				fields = append(fields, "Info")
			}
			if defaultedString(first.Status, "active") != defaultedString(duplicate.Status, "active") {
				fields = append(fields, "Status")
			}
			if first.IgnoreDead != duplicate.IgnoreDead {
				fields = append(fields, "IgnoreDead")
			}
			if defaultedString(first.Origin, "free-list") != defaultedString(duplicate.Origin, "free-list") {
				fields = append(fields, "Origin")
			}
			if first.Priority != duplicate.Priority {
				fields = append(fields, "Priority")
			}
			if len(fields) > 0 {
				return nil, fmt.Errorf("migrate: duplicate sources %s and %s share type+content but conflict in fields: %s",
					first.ID, duplicate.ID, strings.Join(fields, ", "))
			}
			log.Warn().Str("type", first.Type).Str("source_id", duplicate.ID.String()).
				Msg("migrate: dropping duplicate source with identical type+content")
		}
		kept = append(kept, first)
	}
	slices.SortFunc(kept, func(a, b model.Source) int {
		return strings.Compare(a.ID.String(), b.ID.String())
	})
	return kept, nil
}

func checkConflicts(dst *gorm.DB, sources []model.Source, configs []model.Config, sponsors []model.Sponsor,
	formats []model.FormatConfig, accounts []model.CFAccount) (map[string][]string, error) {
	var existingSources []model.Source
	var existingConfigs []model.Config
	var existingSponsors []model.Sponsor
	var existingFormats []model.FormatConfig
	var existingAccounts []model.CFAccount
	for _, step := range []struct {
		name string
		rows any
	}{
		{"sources", &existingSources},
		{"configs", &existingConfigs},
		{"sponsors", &existingSponsors},
		{"format_configs", &existingFormats},
		{"cf_accounts", &existingAccounts},
	} {
		if err := dst.Find(step.rows).Error; err != nil {
			return nil, fmt.Errorf("read target %s: %w", step.name, err)
		}
	}
	skipped := make(map[string][]string, 3)
	var sourceIDs, sponsorIDs, accountIDs []string
	sourceIDs, skipped["sources"] = compareSources(sources, existingSources)
	sponsorIDs, skipped["sponsors"] = compareSponsors(sponsors, existingSponsors)
	accountIDs, skipped["cf_accounts"] = compareCFAccounts(accounts, existingAccounts)
	return skipped, errors.Join(
		conflictError("sources", sourceIDs),
		conflictError("configs", configConflicts(configs, existingConfigs)),
		conflictError("sponsors", sponsorIDs),
		conflictError("format_configs", formatConflicts(formats, existingFormats)),
		conflictError("cf_accounts", accountIDs),
	)
}

// machineConfigKeys are runtime state written by the old instance, not
// operator configuration: quota-exhausted snapshots and check queues from
// a previous life would mis-block CF nodes or resurrect stale queue
// intent in the new database (reaudit5 L5). subscribe_token and
// extaccess_public_host DO migrate — carrying the subscription identity
// over is the point of the migration. Keep in sync with
// internal/api/handler/config_keys.go (importing handler here would
// invert the layering).
var machineConfigKeys = map[string]bool{
	"check_urgent_ids":       true,
	"cf_exhausted_ids":       true,
	"cf_exhausted_day":       true,
	"cf_retest_ids":          true,
	"cf_retest_generations":  true,
	"cf_retest_queued_at":    true,
	"cf_exhausted_state":     true,
	"cf_module":              true,
}

var machineConfigPrefixes = []string{"cf_usage_", "cf_retest_claim_"}

func filterMachineConfigs(configs []model.Config) []model.Config {
	kept := configs[:0]
	for _, c := range configs {
		if machineConfigKeys[c.Key] {
			continue
		}
		machine := false
		for _, prefix := range machineConfigPrefixes {
			if strings.HasPrefix(c.Key, prefix) {
				machine = true
				break
			}
		}
		if !machine {
			kept = append(kept, c)
		}
	}
	if dropped := len(configs) - len(kept); dropped > 0 {
		log.Info().Int("dropped", dropped).
			Msg("migrate: machine-state config rows not migrated (quota/queue state belongs to the old instance)")
	}
	return kept
}

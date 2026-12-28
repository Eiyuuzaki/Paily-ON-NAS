package cfhealth

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"

	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func assignmentAuditDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "assign.sqlite")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	for _, ddl := range []string{
		`CREATE TABLE cf_accounts (id TEXT PRIMARY KEY, node_hosts TEXT, enabled BOOLEAN, health TEXT, last_check_at DATETIME, updated_at DATETIME)`,
		`CREATE TABLE nodes (id TEXT PRIMARY KEY, raw TEXT, server TEXT, cf_account_id TEXT, archived_at DATETIME, updated_at DATETIME)`,
	} {
		if err := db.Exec(ddl).Error; err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func assignmentAuditExec(t *testing.T, db *gorm.DB, query string, args ...any) {
	t.Helper()
	if err := db.Exec(query, args...).Error; err != nil {
		t.Fatal(err)
	}
}

func assignmentAuditOwner(t *testing.T, db *gorm.DB, id uuid.UUID) *uuid.UUID {
	t.Helper()
	var row struct {
		CFAccountID *uuid.UUID
	}
	res := db.Table("nodes").Select("cf_account_id").Where("id = ?", id).Scan(&row)
	if res.Error != nil || res.RowsAffected != 1 {
		t.Fatalf("read node %s: rows=%d err=%v", id, res.RowsAffected, res.Error)
	}
	return row.CFAccountID
}

func assignmentAuditSame(a, b *uuid.UUID) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func TestAssignAccountsConvergesAuditD21(t *testing.T) {
	db := assignmentAuditDB(t)
	broad, specific, disabled, missing := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	for _, a := range []struct {
		id      uuid.UUID
		hosts   string
		enabled bool
	}{
		{broad, "example.com", true},
		{specific, "svc.example.com", true},
		{disabled, "disabled.example.com", false},
	} {
		assignmentAuditExec(t, db, `INSERT INTO cf_accounts (id, node_hosts, enabled) VALUES (?, ?, ?)`, a.id, a.hosts, a.enabled)
	}
	cases := []struct {
		name, host, raw string
		old, want       *uuid.UUID
		archived        bool
	}{
		{"specific", "ignored.example.net", `{"servername":"svc.example.com"}`, &broad, &specific, false},
		{"correction", "relay.example.com", "", &broad, &broad, false},
		{"dangling matched", "svc.example.com", "", &missing, &specific, false},
		{"dangling unmatched", "relay.example.net", "", &missing, nil, false},
		{"disabled existing", "disabled.example.com", "", &disabled, &disabled, false},
		{"disabled new", "disabled.example.com", "", nil, &disabled, false},
		{"unmatched", "relay.example.net", "", &broad, nil, false},
		{"unknown", "relay.example.net", "", nil, nil, false},
		{"archived", "svc.example.com", "", &broad, &broad, true},
		{"ip", "192.0.2.1", "", &broad, nil, false},
		{"empty", "", "", &broad, nil, false},
	}
	ids := make([]uuid.UUID, len(cases))
	changed := 0
	for i, tc := range cases {
		ids[i] = uuid.New()
		var archived any
		if tc.archived {
			archived = "2025-01-01"
		}
		assignmentAuditExec(t, db, `INSERT INTO nodes (id, raw, server, cf_account_id, archived_at) VALUES (?, ?, ?, ?, ?)`,
			ids[i], tc.raw, tc.host, tc.old, archived)
		if !assignmentAuditSame(tc.old, tc.want) {
			changed++
		}
	}
	if n, err := AssignAccounts(context.Background(), db); err != nil || n != changed {
		t.Fatalf("first convergence: changed=%d want=%d err=%v", n, changed, err)
	}
	for i, tc := range cases {
		if got := assignmentAuditOwner(t, db, ids[i]); !assignmentAuditSame(got, tc.want) {
			t.Fatalf("%s: owner=%v want=%v", tc.name, got, tc.want)
		}
	}
	// Correcting a declaration must migrate an already owned node (audit D-21).
	assignmentAuditExec(t, db, `UPDATE cf_accounts SET node_hosts = ? WHERE id = ?`, "svc.example.com,relay.example.com", specific)
	if n, err := AssignAccounts(context.Background(), db); err != nil || n != 1 {
		t.Fatalf("corrected declaration: changed=%d err=%v", n, err)
	}
	if got := assignmentAuditOwner(t, db, ids[1]); got == nil || *got != specific {
		t.Fatalf("corrected owner=%v want=%s", got, specific)
	}
	if n, err := AssignAccounts(context.Background(), db); err != nil || n != 0 {
		t.Fatalf("stable convergence: changed=%d err=%v", n, err)
	}
}

func TestAssignAccountsRollbackAuditD21(t *testing.T) {
	db := assignmentAuditDB(t)
	account := uuid.New()
	first, second := uuid.New(), uuid.New()
	assignmentAuditExec(t, db, `INSERT INTO cf_accounts (id, node_hosts, enabled) VALUES (?, 'example.com', true)`, account)
	for _, id := range []uuid.UUID{first, second} {
		assignmentAuditExec(t, db, `INSERT INTO nodes (id, raw, server) VALUES (?, '{}', 'relay.example.com')`, id)
	}
	// Fail after the first ordered write to detect partial commits (audit D-21).
	assignmentAuditExec(t, db, `CREATE TRIGGER reject_second BEFORE UPDATE OF cf_account_id ON nodes
		WHEN EXISTS (SELECT 1 FROM nodes WHERE cf_account_id IS NOT NULL)
		BEGIN SELECT RAISE(ABORT, 'assignment rejected'); END`)
	if n, err := AssignAccounts(context.Background(), db); err == nil || n != 0 {
		t.Fatalf("failed convergence: changed=%d err=%v", n, err)
	}
	for _, id := range []uuid.UUID{first, second} {
		if owner := assignmentAuditOwner(t, db, id); owner != nil {
			t.Fatalf("rolled-back node %s has owner %s", id, *owner)
		}
	}
}

func TestRefreshAllDiscardsChangedAccount(t *testing.T) {
	db := assignmentAuditDB(t)
	assignmentAuditExec(t, db, "ALTER TABLE nodes ADD COLUMN alive BOOLEAN")
	id := uuid.New()
	assignmentAuditExec(t, db, `INSERT INTO cf_accounts (id, health, updated_at) VALUES (?, 'ok', ?)`, id, time.Now().UTC())
	// Simulate an ownership edit landing after the initial account read.
	changed := false
	if err := db.Callback().Update().Before("gorm:update").Register("test:invalidate_owner", func(tx *gorm.DB) {
		if changed {
			return
		}
		changed = true
		tx.AddError(tx.Session(&gorm.Session{NewDB: true}).Exec(
			"UPDATE cf_accounts SET health='unknown', updated_at=?, last_check_at=NULL WHERE id=?", time.Now().Add(time.Minute).UTC(), id).Error)
	}); err != nil {
		t.Fatal(err)
	}
	n, err := RefreshAll(context.Background(), db)
	if err != nil || n != 0 || !changed {
		t.Fatalf("stale refresh count %d, changed %v, err %v", n, changed, err)
	}
	var a model.CFAccount
	if err := db.First(&a, "id = ?", id).Error; err != nil {
		t.Fatal(err)
	}
	if a.Health != Unknown || a.LastCheckAt != nil {
		t.Fatal("stale verdict was published")
	}
	if n, err = RefreshAll(context.Background(), db); err != nil || n != 1 {
		t.Fatalf("fresh refresh count %d, err %v", n, err)
	}
}

func TestLegacyHealthRefresh(t *testing.T) {
	db := assignmentAuditDB(t)
	assignmentAuditExec(t, db, "ALTER TABLE nodes ADD COLUMN alive BOOLEAN")
	id := uuid.New()
	assignmentAuditExec(t, db, "INSERT INTO cf_accounts (id,health) VALUES (?, 'ok')", id)
	n, err := RefreshAll(t.Context(), db)
	if err != nil || n != 1 {
		t.Fatalf("legacy row skipped: n=%d err=%v", n, err)
	}
	var a model.CFAccount
	if err := db.First(&a, "id = ?", id).Error; err != nil {
		t.Fatal(err)
	}
	if a.Health != Unknown || a.LastCheckAt == nil || a.UpdatedAt.IsZero() {
		t.Fatal("legacy version not initialized")
	}
	// A delayed result using the original NULL snapshot must now lose.
	if stored, err := StoreHealth(db, model.CFAccount{ID: id}, "ok", time.Now()); err != nil || stored {
		t.Fatalf("stale NULL snapshot accepted=%v err=%v", stored, err)
	}
}

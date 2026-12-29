package checkqueue

import (
	"errors"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// The lease SQL binds Go times instead of CURRENT_TIMESTAMP/interval so the
// queue runs on SQLite as well as PostgreSQL (R3-01). Exercise the full
// Enqueue -> Claim -> Acknowledge flow plus the quota-skip branch.
func TestSQLiteEnqueueClaimAcknowledgeWithQuotaSkip(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:checkqueue-"+uuid.NewString()+"?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Node{}, &model.Config{}, &model.UrgentCheck{}, &model.CheckerRun{}); err != nil {
		t.Fatal(err)
	}

	exhaustedAcct, availableAcct := uuid.New(), uuid.New()
	exhaustedID, availableID := uuid.New(), uuid.New()
	if err := db.Create(&model.Node{ID: exhaustedID, Hash: "hash-exhausted", Server: "192.0.2.1", Protocol: "vless", CFAccountID: &exhaustedAcct}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Node{ID: availableID, Hash: "hash-available", Server: "192.0.2.2", Protocol: "vless", CFAccountID: &availableAcct}).Error; err != nil {
		t.Fatal(err)
	}
	configs := []model.Config{
		{Key: "cf_exhausted_ids", Value: exhaustedAcct.String()},
		{Key: "cf_exhausted_day", Value: time.Now().UTC().Format("2006-01-02")},
	}
	if err := db.Create(&configs).Error; err != nil {
		t.Fatal(err)
	}
	if added, total, err := Enqueue(db, []uuid.UUID{exhaustedID, availableID}); err != nil {
		t.Fatal(err)
	} else if added != 2 || total != 2 {
		t.Fatalf("Enqueue = %d/%d, want 2/2", added, total)
	}
	if n, err := Count(db); err != nil || n != 1 {
		t.Fatalf("before first claim pending=%d, want 1, err=%v", n, err)
	}

	run := uuid.New()
	nodes, err := Claim(db, "sqlite-test", run, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 1 || nodes[0].ID != availableID {
		t.Fatalf("Claim returned %v, want only %s", nodes, availableID)
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		return Acknowledge(tx, "sqlite-test", run, []uuid.UUID{availableID})
	}); err != nil {
		t.Fatal(err)
	}

	nodes, err = Claim(db, "sqlite-test", uuid.New(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 0 {
		t.Fatalf("Claim returned quota-exhausted node(s): %v", nodes)
	}
}

func TestMixedUrgentLeases(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:"+uuid.NewString()+"?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	if err := db.AutoMigrate(&model.UrgentCheck{}); err != nil {
		t.Fatal(err)
	}
	run, other := uuid.New(), uuid.New()
	future, past := time.Now().UTC().Add(time.Hour), time.Now().UTC().Add(-time.Hour)
	rows := []model.UrgentCheck{
		{NodeID: id(1), RunID: &run, CheckerTag: "one", LeaseUntil: &future},
		{NodeID: id(2), RunID: &other, CheckerTag: "one", LeaseUntil: &future},
		{NodeID: id(3), RunID: &run, CheckerTag: "one", LeaseUntil: &past},
		{NodeID: id(4), RunID: &run, CheckerTag: "one", LeaseUntil: &future, Version: 1},
		{NodeID: id(5), RunID: &run, CheckerTag: "two", LeaseUntil: &future},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	for _, bad := range []byte{2, 3, 5, 6} {
		err := db.Transaction(func(tx *gorm.DB) error { return Acknowledge(tx, "one", run, []uuid.UUID{id(1), id(bad)}) })
		if !errors.Is(err, ErrLease) {
			t.Fatalf("mixed batch %d accepted: %v", bad, err)
		}
	}
	// The failed transactions must leave a corrected retry possible. Node 4
	// still belongs to the run but a new request for it must survive.
	if err := db.Transaction(func(tx *gorm.DB) error { return Acknowledge(tx, "one", run, []uuid.UUID{id(1), id(4)}) }); err != nil {
		t.Fatal(err)
	}
	var left []model.UrgentCheck
	if err := db.Order("node_id").Find(&left).Error; err != nil {
		t.Fatal(err)
	}
	if len(left) != 4 || left[0].NodeID != id(2) || left[2].NodeID != id(4) || left[2].RunID != nil || left[2].LeaseUntil != nil {
		t.Fatal("retry lost newer or unrelated work")
	}
}

func TestMixedEmptyAckPreservesExpired(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:"+uuid.NewString()+"?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	if err := db.AutoMigrate(&model.UrgentCheck{}); err != nil {
		t.Fatal(err)
	}
	run := uuid.New()
	future, past := time.Now().UTC().Add(time.Hour), time.Now().UTC().Add(-time.Hour)
	rows := []model.UrgentCheck{
		{NodeID: id(1), RunID: &run, CheckerTag: "one", LeaseUntil: &future},
		{NodeID: id(2), RunID: &run, CheckerTag: "one", LeaseUntil: &past},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Transaction(func(tx *gorm.DB) error { return AcknowledgeRun(tx, "one", run) }); err != nil {
		t.Fatal(err)
	}
	var row model.UrgentCheck
	if err := db.First(&row, "node_id = ?", id(2)).Error; err != nil {
		t.Fatal(err)
	}
	if row.LeaseUntil == nil || !row.LeaseUntil.Equal(past) {
		t.Fatal("empty acknowledgement delayed an expired task")
	}
}

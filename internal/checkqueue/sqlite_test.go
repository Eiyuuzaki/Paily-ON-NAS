package checkqueue

import (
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

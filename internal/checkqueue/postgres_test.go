package checkqueue_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/checkqueue"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/pgtest"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Exercise real lock contention in the disposable pgtest cluster. Wait for a
// queued backend instead of assuming a goroutine has reached the database.
func TestPostgresLeaseWait(t *testing.T) {
	db := pgtest.Open(t)
	node := model.Node{ID: uuid.New(), Hash: uuid.NewString(), Server: "example.invalid", Protocol: "http", Raw: "{}"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	if _, _, err := checkqueue.Enqueue(db, []uuid.UUID{node.ID}); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"ack", "ack-run", "claim"} {
		t.Run(op, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			conn := db.WithContext(ctx)
			run := uuid.New()
			tx := conn.Begin()
			if tx.Error != nil {
				t.Fatal(tx.Error)
			}
			defer tx.Rollback()
			if err := tx.Exec("SELECT pg_advisory_xact_lock(733921, 1)").Error; err != nil {
				t.Fatal(err)
			}
			until := time.Now().UTC().Add(1500 * time.Millisecond)
			if op != "claim" {
				if err := tx.Model(&model.UrgentCheck{}).Where("node_id = ?", node.ID).Updates(map[string]any{
					"run_id": run, "checker_tag": "fixture", "lease_until": until, "claimed_version": gorm.Expr("version"),
				}).Error; err != nil {
					t.Fatal(err)
				}
			}
			done := make(chan error, 1)
			go func() {
				if op == "claim" {
					nodes, err := checkqueue.Claim(conn, "fixture", run, time.Second)
					if err == nil && (len(nodes) != 1 || nodes[0].ID != node.ID) {
						err = errors.New("missing claimed node")
					}
					done <- err
					return
				}
				done <- conn.Transaction(func(q *gorm.DB) error {
					if op == "ack" {
						return checkqueue.Acknowledge(q, "fixture", run, []uuid.UUID{node.ID})
					}
					return checkqueue.AcknowledgeRun(q, "fixture", run)
				})
			}()
			for {
				var waiting bool
				if err := tx.Raw("SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype='advisory' AND NOT granted AND classid=733921 AND objid=1)").Scan(&waiting).Error; err != nil {
					t.Fatal(err)
				}
				if time.Now().After(until) {
					t.Fatal("no lock contention before deadline")
				}
				if waiting {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			time.Sleep(time.Until(until) + 30*time.Millisecond)
			released := time.Now().UTC()
			if err := tx.Commit().Error; err != nil {
				t.Fatal(err)
			}
			err := <-done
			if op != "claim" && !errors.Is(err, checkqueue.ErrLease) {
				t.Fatalf("late %s: %v", op, err)
			}
			if op == "claim" && err != nil {
				t.Fatal(err)
			}
			var row model.UrgentCheck
			if err := conn.First(&row, "node_id = ?", node.ID).Error; err != nil {
				t.Fatal(err)
			}
			if row.RunID == nil || *row.RunID != run || row.LeaseUntil == nil {
				t.Fatal("wrong lease holder")
			}
			if op == "claim" && row.LeaseUntil.Before(released.Add(time.Second-time.Millisecond)) {
				t.Fatal("lock wait consumed new lease")
			}
		})
	}
}

func TestSQLiteImportCapacity(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := db.AutoMigrate(&model.Node{}, &model.Config{}, &model.UrgentCheck{}); err != nil {
		t.Fatal(err)
	}
	checkImportCapacity(t, db)
}

func TestPostgresImportCapacity(t *testing.T) {
	checkImportCapacity(t, pgtest.Open(t))
}

func checkImportCapacity(t *testing.T, db *gorm.DB) {
	t.Helper()
	ids := make([]uuid.UUID, checkqueue.MaxQueue-1)
	for i := range ids {
		ids[i] = uuid.New()
	}
	// ImportPending prunes unleased rows whose node is gone (reaudit4),
	// so the capacity fixture needs real node rows behind its ids.
	first, second := uuid.New(), uuid.New()
	nodes := make([]model.Node, 0, len(ids)+2)
	for _, id := range append(append([]uuid.UUID{}, ids...), first, second) {
		nodes = append(nodes, model.Node{ID: id, Hash: id.String(), Server: "192.0.2.1", Protocol: "vless"})
	}
	if err := db.CreateInBatches(nodes, 500).Error; err != nil {
		t.Fatal(err)
	}
	if _, _, err := checkqueue.Enqueue(db, ids); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	retired := model.Node{ID: uuid.New(), Hash: uuid.NewString(), Protocol: "http", Server: "retired.example", ArchivedAt: &now}
	if err := db.Create(&retired).Error; err != nil {
		t.Fatal(err)
	}
	value := strings.Join([]string{ids[0].String(), uuid.Nil.String(), retired.ID.String(), uuid.NewString(), first.String(), first.String(), second.String()}, ",")
	if err := db.Create(&model.Config{Key: checkqueue.Key, Value: value}).Error; err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := checkqueue.ImportPending(db); err != nil {
			t.Fatal(err)
		}
		var rows []model.UrgentCheck
		if err := db.Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		if len(rows) != checkqueue.MaxQueue {
			t.Fatalf("capacity: got %d, want %d", len(rows), checkqueue.MaxQueue)
		}
		seen := map[uuid.UUID]bool{}
		for _, row := range rows {
			seen[row.NodeID] = true
		}
		if !seen[first] || seen[second] || seen[uuid.Nil] {
			t.Fatal("wrong legacy import order")
		}
		for _, id := range ids {
			if !seen[id] {
				t.Fatal("existing task lost")
			}
		}
	}
	// The same validation applies after migration. Retired unleased nodes
	// must not prevent an active request from entering a full queue.
	if err := db.Model(&model.Node{}).Where("id <> ?", second).Update("archived_at", now).Error; err != nil {
		t.Fatal(err)
	}
	got, err := checkqueue.EnqueueWithStats(db, []uuid.UUID{first, first, uuid.New(), second, second})
	want := checkqueue.EnqueueStats{Added: 1, Total: 1, Pending: 1, Inactive: 2}
	if err != nil || got != want {
		t.Fatalf("enqueue after retirement: got %+v, want %+v, err %v", got, want, err)
	}
	// Quota may change between enqueue and the first claim. The row
	// continues to occupy a slot, but is not currently dispatchable.
	acct := uuid.New()
	if err := db.Model(&model.Node{}).Where("id = ?", second).Update("cf_account_id", acct).Error; err != nil {
		t.Fatal(err)
	}
	for _, c := range []model.Config{
		{Key: "cf_exhausted_day", Value: now.Format("2006-01-02")},
		{Key: "cf_exhausted_ids", Value: acct.String()},
	} {
		if err := db.Save(&c).Error; err != nil {
			t.Fatal(err)
		}
	}
	got, err = checkqueue.EnqueueWithStats(db, nil)
	if err != nil || got.Pending != 0 || got.Total != 1 {
		t.Fatalf("after quota change pending=%d total=%d, want 0/1 err=%v", got.Pending, got.Total, err)
	}
	if err := db.Model(&model.Config{}).Where("key = ?", "cf_exhausted_day").Update("value", now.Add(-24*time.Hour).Format("2006-01-02")).Error; err != nil {
		t.Fatal(err)
	}
	if n, err := checkqueue.Count(db); err != nil || n != 1 {
		t.Fatalf("new day pending=%d, want 1, err=%v", n, err)
	}
}

package cleanup

import (
	"context"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// R11 B-2: a node that succeeded long ago, whose success rows were
// then retention-pruned, must not be retired by the never-alive rules
// (which would bypass a disabled dead-retention policy). The
// ever_succeeded marker stamped before pruning is what protects it;
// a genuinely never-alive node is still archived.
func TestEverSucceededMarkerSurvivesHistoryPruning(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:r11-ever-succeeded?mode=memory&cache=shared"),
		&gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Node{}, &model.NodeInitialCheck{}); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	seed := func(hash string, alive bool) uuid.UUID {
		id := uuid.New()
		node := model.Node{
			ID: id, Hash: hash, Server: "192.0.2.1", Port: 443,
			Protocol: "vless", Raw: "{}", Alive: alive,
			CreatedAt: now.AddDate(0, 0, -30), UpdatedAt: now,
		}
		if err := db.Create(&node).Error; err != nil {
			t.Fatal(err)
		}
		return id
	}
	check := func(nodeID uuid.UUID, latency int, at time.Time) {
		row := model.NodeInitialCheck{NodeID: nodeID, LatencyMs: latency, CheckedAt: at}
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}

	// Succeeded 9 days ago, failing since, probed recently.
	everID := seed("ever", false)
	successAt := now.AddDate(0, 0, -9)
	check(everID, 120, successAt)
	for i := 0; i < 5; i++ {
		check(everID, -1, now.Add(-time.Duration(i)*time.Hour))
	}
	// Never succeeded, same failure shape: the control.
	neverID := seed("never", false)
	for i := 0; i < 5; i++ {
		check(neverID, -1, now.Add(-time.Duration(i)*time.Hour))
	}
	// Currently alive with no surviving success row (pruned before the
	// marker existed): alive alone must stamp it.
	aliveID := seed("alive", true)

	ctx := context.Background()
	if err := stampEverSucceeded(ctx, db); err != nil {
		t.Fatal(err)
	}
	var ever model.Node
	if err := db.First(&ever, "id = ?", everID).Error; err != nil {
		t.Fatal(err)
	}
	if !ever.EverSucceeded {
		t.Fatal("ever-succeeded node was not stamped")
	}
	if ever.LastSuccessAt == nil || !ever.LastSuccessAt.Equal(successAt) {
		t.Fatalf("last_success_at = %v, want %v", ever.LastSuccessAt, successAt)
	}
	var alive model.Node
	if err := db.First(&alive, "id = ?", aliveID).Error; err != nil {
		t.Fatal(err)
	}
	if !alive.EverSucceeded {
		t.Fatal("alive node was not stamped from alive=true")
	}

	// Retention pruning deletes the success row; the marker and
	// last_success_at must not regress on the next stamp.
	if err := db.Where("node_id = ? AND latency_ms <> -1", everID).
		Delete(&model.NodeInitialCheck{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := stampEverSucceeded(ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := db.First(&ever, "id = ?", everID).Error; err != nil {
		t.Fatal(err)
	}
	if !ever.EverSucceeded || ever.LastSuccessAt == nil || !ever.LastSuccessAt.Equal(successAt) {
		t.Fatalf("marker regressed after pruning: %+v", ever)
	}

	// Both never-alive rules spare the ever-succeeded node and still
	// retire the control.
	if _, err := archiveNeverAliveNodes(ctx, db, now.AddDate(0, 0, -3)); err != nil {
		t.Fatal(err)
	}
	if _, err := archiveNeverAliveByChecks(ctx, db, 5); err != nil {
		t.Fatal(err)
	}
	if err := db.First(&ever, "id = ?", everID).Error; err != nil {
		t.Fatal(err)
	}
	if ever.ArchivedAt != nil {
		t.Fatal("ever-succeeded node was archived by a never-alive rule after its success rows were pruned")
	}
	var never model.Node
	if err := db.First(&never, "id = ?", neverID).Error; err != nil {
		t.Fatal(err)
	}
	if never.ArchivedAt == nil {
		t.Fatal("never-alive control node was not archived")
	}
}

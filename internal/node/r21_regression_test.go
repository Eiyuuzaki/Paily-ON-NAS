package node

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestBacklogCapDoesNotThrottlePrioritySources(t *testing.T) {
	for _, tc := range []struct {
		name            string
		priority        int
		wantNewMappings int64
	}{
		{name: "priority source is exempt", priority: 1, wantNewMappings: 3},
		{name: "priority zero is throttled", priority: 0, wantNewMappings: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "backlog.db")), &gorm.Config{Logger: logger.Discard})
			if err != nil {
				t.Fatal(err)
			}
			sqlDB, err := db.DB()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = sqlDB.Close() })
			if err := db.AutoMigrate(&model.Source{}, &model.Node{}, &model.NodeSource{}, &model.FetchInbox{}, &model.Config{}, &model.NodeInitialCheck{}, &model.NodeDeepCheck{}); err != nil {
				t.Fatal(err)
			}

			// Seed one unprobed node before enabling the backlog cap.
			ctx := context.Background()
			srcID := uuid.New()
			if err := db.Create(&model.Source{ID: srcID, Type: "subscribe", Content: "x", Status: "active", Priority: tc.priority}).Error; err != nil {
				t.Fatal(err)
			}
			u := NewUpsertService(db)
			seedInbox := uuid.New()
			if err := db.Create(&model.FetchInbox{ID: seedInbox, Payload: []byte("{}")}).Error; err != nil {
				t.Fatal(err)
			}
			seed := json.RawMessage(`{"name":"seed","type":"http","server":"8.8.8.8","port":443,"username":"seed","password":"p"}`)
			if err := u.UpsertFromFetchResult(ctx, srcID, seedInbox, true, []json.RawMessage{seed}); err != nil {
				t.Fatal(err)
			}

			for _, config := range []model.Config{
				{Key: "ingress_backlog_soft", Value: "1"},
				{Key: "ingress_backlog_hard", Value: "2"},
				{Key: "ingress_backlog_soft_cap", Value: "1"},
				{Key: "ingress_backlog_hard_cap", Value: "1"},
			} {
				if err := db.Create(&config).Error; err != nil {
					t.Fatal(err)
				}
			}
			inboxID := uuid.New()
			if err := db.Create(&model.FetchInbox{ID: inboxID, Payload: []byte("{}")}).Error; err != nil {
				t.Fatal(err)
			}
			// Seed stays in the second round: dropping it would prune its
			// mapping (and touch tables this fixture does not migrate).
			incoming := []json.RawMessage{seed}
			for i := 0; i < 3; i++ {
				incoming = append(incoming, json.RawMessage(fmt.Sprintf(`{"name":"new-%d","type":"http","server":"8.8.4.%d","port":443,"username":"u%d","password":"p"}`, i, i+1, i)))
			}
			if err := u.UpsertFromFetchResult(ctx, srcID, inboxID, true, incoming); err != nil {
				t.Fatal(err)
			}
			var mappings int64
			if err := db.Model(&model.NodeSource{}).Where("source_id = ?", srcID).Count(&mappings).Error; err != nil {
				t.Fatal(err)
			}
			if got := mappings - 1; got != tc.wantNewMappings {
				t.Fatalf("new mappings = %d, want %d", got, tc.wantNewMappings)
			}
		})
	}
}

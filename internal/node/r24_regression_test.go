package node

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/google/uuid"
)

func TestAllRetiredSnapshotPrunesOldMappings(t *testing.T) {
	db := r11OpenDB(t)
	src := r11Source(t, db, 1)
	oldID := r11Node(t, db, src, "8.8.8.8", 443, "old-user")
	retiredID := r11Node(t, db, src, "8.8.4.4", 443, "retired-user")
	if err := db.Model(&model.Node{}).Where("id = ?", retiredID).Update("archived_at", time.Now()).Error; err != nil {
		t.Fatal(err)
	}

	nodes := []json.RawMessage{
		httpNodeRaw(t, "8.8.4.4", 443, "retired-user", "p-retired-user", "r"),
	}
	err := NewUpsertService(db).UpsertFromFetchResult(context.Background(), src, uuid.Nil, true, nodes)
	if err != nil {
		t.Fatal(err)
	}
	if r11Mapped(t, db, src, oldID) {
		t.Fatal("old mapping was not pruned")
	}
}

func TestAllGateRejectedSnapshotKeepsOldMappings(t *testing.T) {
	db := r11OpenDB(t)
	if err := db.Create(&model.Config{Key: "ingress_max_per_endpoint", Value: "1"}).Error; err != nil {
		t.Fatal(err)
	}
	src := r11Source(t, db, 1)
	other := r11Source(t, db, 1)
	oldID := r11Node(t, db, src, "8.8.8.8", 443, "old-user")
	elsewhereID := r11Node(t, db, src, "8.8.4.4", 443, "else-user")
	r11Node(t, db, other, "8.8.8.8", 443, "other-user")

	nodes := []json.RawMessage{
		httpNodeRaw(t, "8.8.8.8", 443, "new-user", "p-new", "r"),
	}
	err := NewUpsertService(db).UpsertFromFetchResult(context.Background(), src, uuid.Nil, true, nodes)
	if err != nil {
		t.Fatal(err)
	}
	if !r11Mapped(t, db, src, oldID) {
		t.Fatal("old mapping was not kept")
	}
	if !r11Mapped(t, db, src, elsewhereID) {
		t.Fatal("elsewhere mapping was not kept")
	}
}

func TestMixedRetiredAndQuotaRejectedSnapshotPrunesOnlyRetiredMappings(t *testing.T) {
	db := r11OpenDB(t)
	if err := db.Create(&model.Config{Key: "ingress_max_per_endpoint", Value: "1"}).Error; err != nil {
		t.Fatal(err)
	}
	src := r11Source(t, db, 1)
	other := r11Source(t, db, 1)
	retiredID := r11Node(t, db, src, "9.9.9.9", 443, "retired-user")
	oldAtRejectedEndpoint := r11Node(t, db, src, "8.8.8.8", 443, "old-user")
	absentNonRetired := r11Node(t, db, src, "8.8.4.4", 443, "absent-user")
	r11Node(t, db, other, "8.8.8.8", 443, "other-user") // saturates 8.8.8.8 so the new replacement is gate-rejected

	if err := db.Model(&model.Node{}).Where("id = ?", retiredID).
		Update("archived_at", time.Now()).Error; err != nil {
		t.Fatal(err)
	}

	nodes := []json.RawMessage{
		// Retired hash: dropped by the gate without entering rejected.
		httpNodeRaw(t, "9.9.9.9", 443, "retired-user", "p-retired-user"),
		// Brand-new replacement at a saturated endpoint: gate-rejected.
		httpNodeRaw(t, "8.8.8.8", 443, "new-user", "p-new-user"),
	}

	u := NewUpsertService(db)
	for run := 0; run < 2; run++ {
		if err := u.UpsertFromFetchResult(context.Background(), src, uuid.Nil, true, nodes); err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
		if r11Mapped(t, db, src, retiredID) {
			t.Fatalf("run %d: retired mapping was kept by mixed all-rejected branch", run)
		}
		if !r11Mapped(t, db, src, oldAtRejectedEndpoint) {
			t.Fatalf("run %d: mapping at gate-rejected endpoint was removed", run)
		}
		if !r11Mapped(t, db, src, absentNonRetired) {
			t.Fatalf("run %d: non-retired absent mapping was removed in partial capacity guard", run)
		}
	}
}

func httpNodeRaw(t *testing.T, server string, port int, username, cred string, name ...string) json.RawMessage {
	t.Helper()
	fields := map[string]any{"type": "http", "server": server, "port": port, "username": username}
	fields["password"] = cred
	if len(name) > 0 {
		fields["name"] = name[0]
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return json.RawMessage(raw)
}

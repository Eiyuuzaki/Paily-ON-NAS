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
		json.RawMessage(`{"name":"r","type":"http","server":"8.8.4.4","port":443,"username":"retired-user","password":"p-retired-user"}`),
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
		json.RawMessage(`{"name":"r","type":"http","server":"8.8.8.8","port":443,"username":"new-user","password":"p-new"}`),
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

package node

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// R14/C-01: a node carrying only the alias key "Server" (no lowercase
// "server") must still go through the hostname DNS guard: the pre-scan
// used to read the unfolded map, miss the host, and admit a name that
// resolves into reserved space once the ingest loop folded the alias.
func TestIngestGuardRejectsAliasServerKeyReserved(t *testing.T) {
	stubLookupHost(t, map[string][]string{"evil.example": {"127.0.0.1"}}, nil)
	db := r11OpenDB(t)
	src := r11Source(t, db, 1)
	feed := []json.RawMessage{
		json.RawMessage(`{"name":"e","type":"http","Server":"evil.example","port":443,"username":"u1","password":"p1"}`),
		json.RawMessage(`{"name":"g","type":"http","server":"8.8.8.8","port":443,"username":"u2","password":"p2"}`),
	}
	if err := NewUpsertService(db).UpsertFromFetchResult(context.Background(), src, uuid.Nil, true, feed); err != nil {
		t.Fatal(err)
	}
	var evil int64
	if err := db.Model(&model.Node{}).Where("server = ?", "evil.example").Count(&evil).Error; err != nil {
		t.Fatal(err)
	}
	if evil != 0 {
		t.Fatal("reserved-resolving node admitted under alias Server key")
	}
	var good int64
	if err := db.Model(&model.Node{}).Where("server = ?", "8.8.8.8").Count(&good).Error; err != nil {
		t.Fatal(err)
	}
	if good != 1 {
		t.Fatalf("public node count = %d, want 1", good)
	}
}

func r14Config(t *testing.T, db *gorm.DB, key, value string) {
	t.Helper()
	if err := db.Create(&model.Config{Key: key, Value: value}).Error; err != nil {
		t.Fatal(err)
	}
}

func r14SSNode(t *testing.T, db *gorm.DB, sourceID uuid.UUID, server, password string) uuid.UUID {
	t.Helper()
	fields := map[string]any{"type": "ss", "server": server, "port": float64(443), "cipher": "aes-128-gcm", "password": password}
	raw, _ := json.Marshal(fields)
	n := &model.Node{
		ID: uuid.New(), Hash: nodeHash(fields), Server: server, Port: 443,
		Protocol: "ss", Raw: string(raw), CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if n.Hash == "" {
		t.Fatal("empty hash for fixture node")
	}
	if err := db.Create(n).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeSource{NodeID: n.ID, SourceID: sourceID, CreatedAt: time.Now()}).Error; err != nil {
		t.Fatal(err)
	}
	return n.ID
}

func r14Mappings(t *testing.T, db *gorm.DB, sourceID uuid.UUID) int64 {
	t.Helper()
	var count int64
	if err := db.Model(&model.NodeSource{}).Where("source_id = ?", sourceID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	return count
}

// R14/C-02: a node shared with another source keeps occupying its
// endpoint slot when this source's snapshot drops it, so a new hash at
// the same endpoint must still hit maxPerEndpoint.
func TestGateSharedNodeStillCountsEndpointSlot(t *testing.T) {
	db := r11OpenDB(t)
	r14Config(t, db, "ingress_max_per_endpoint", "1")
	src := r11Source(t, db, 1)
	other := r11Source(t, db, 1)
	sharedID := r11Node(t, db, src, "8.8.8.8", 443, "shared-user")
	if err := db.Create(&model.NodeSource{NodeID: sharedID, SourceID: other, CreatedAt: time.Now()}).Error; err != nil {
		t.Fatal(err)
	}

	replacement := json.RawMessage(`{"name":"r","type":"http","server":"8.8.8.8","port":443,"username":"new-user","password":"p-new"}`)
	elsewhere := json.RawMessage(`{"name":"e","type":"http","server":"8.8.4.4","port":443,"username":"else-user","password":"p-else"}`)
	if err := NewUpsertService(db).UpsertFromFetchResult(context.Background(), src, uuid.Nil, true,
		[]json.RawMessage{replacement, elsewhere}); err != nil {
		t.Fatal(err)
	}
	var atEndpoint int64
	if err := db.Model(&model.Node{}).Where("server = ? AND port = ?", "8.8.8.8", 443).Count(&atEndpoint).Error; err != nil {
		t.Fatal(err)
	}
	if atEndpoint != 1 {
		t.Fatalf("nodes at shared endpoint = %d, want 1 (new hash must be capped out)", atEndpoint)
	}
	if !r11Mapped(t, db, other, sharedID) {
		t.Fatal("shared node lost its other-source mapping")
	}
}

// R14/C-02 exactness: an existing shared hash already counted in the
// base endpoint count must not be counted again, or a cap-2 endpoint
// with one shared node would wrongly reject a second hash.
func TestGateExistingSharedHashNotDoubleCounted(t *testing.T) {
	db := r11OpenDB(t)
	r14Config(t, db, "ingress_max_per_endpoint", "2")
	src := r11Source(t, db, 1)
	other := r11Source(t, db, 1)
	sharedID := r11Node(t, db, src, "8.8.8.8", 443, "shared-user")
	if err := db.Create(&model.NodeSource{NodeID: sharedID, SourceID: other, CreatedAt: time.Now()}).Error; err != nil {
		t.Fatal(err)
	}

	same := json.RawMessage(`{"name":"a","type":"http","server":"8.8.8.8","port":443,"username":"shared-user","password":"p-shared-user"}`)
	second := json.RawMessage(`{"name":"b","type":"http","server":"8.8.8.8","port":443,"username":"second-user","password":"p-second"}`)
	if err := NewUpsertService(db).UpsertFromFetchResult(context.Background(), src, uuid.Nil, true,
		[]json.RawMessage{same, second}); err != nil {
		t.Fatal(err)
	}
	if got := r14Mappings(t, db, src); got != 2 {
		t.Fatalf("mappings = %d, want 2 (second hash fits cap 2)", got)
	}
}

// R14/C-03: a source at the zero-yield quota replacing its own nodes
// with new hashes of the same protocol must not deadlock: its solely-
// owned old nodes free their quota slots for the replacement snapshot.
func TestGateZeroYieldSelfReplacement(t *testing.T) {
	db := r11OpenDB(t)
	r14Config(t, db, "ingress_zero_yield_quota", "2")
	src := r11Source(t, db, 1)
	old1 := r14SSNode(t, db, src, "8.8.8.8", "old-1")
	old2 := r14SSNode(t, db, src, "8.8.4.4", "old-2")

	feed := []json.RawMessage{
		json.RawMessage(`{"name":"n1","type":"ss","server":"1.1.1.1","port":443,"cipher":"aes-128-gcm","password":"new-1"}`),
		json.RawMessage(`{"name":"n2","type":"ss","server":"1.0.0.1","port":443,"cipher":"aes-128-gcm","password":"new-2"}`),
	}
	if err := NewUpsertService(db).UpsertFromFetchResult(context.Background(), src, uuid.Nil, true, feed); err != nil {
		t.Fatal(err)
	}
	if got := r14Mappings(t, db, src); got != 2 {
		t.Fatalf("mappings = %d, want 2 (replacement snapshot admitted)", got)
	}
	if r11Mapped(t, db, src, old1) || r11Mapped(t, db, src, old2) {
		t.Fatal("old zero-yield mappings kept after self-replacement")
	}
}

// R14/C-03 exactness: solely-owned existing hashes in the snapshot
// still occupy quota, so at quota 2 an extra new hash is rejected.
func TestGateZeroYieldExistingStillCountsQuota(t *testing.T) {
	db := r11OpenDB(t)
	r14Config(t, db, "ingress_zero_yield_quota", "2")
	src := r11Source(t, db, 1)
	r14SSNode(t, db, src, "8.8.8.8", "old-1")
	r14SSNode(t, db, src, "8.8.4.4", "old-2")

	feed := []json.RawMessage{
		json.RawMessage(`{"name":"a","type":"ss","server":"8.8.8.8","port":443,"cipher":"aes-128-gcm","password":"old-1"}`),
		json.RawMessage(`{"name":"b","type":"ss","server":"8.8.4.4","port":443,"cipher":"aes-128-gcm","password":"old-2"}`),
		json.RawMessage(`{"name":"c","type":"ss","server":"1.1.1.1","port":443,"cipher":"aes-128-gcm","password":"new-1"}`),
	}
	if err := NewUpsertService(db).UpsertFromFetchResult(context.Background(), src, uuid.Nil, true, feed); err != nil {
		t.Fatal(err)
	}
	if got := r14Mappings(t, db, src); got != 2 {
		t.Fatalf("mappings = %d, want 2 (extra new hash over quota rejected)", got)
	}
}

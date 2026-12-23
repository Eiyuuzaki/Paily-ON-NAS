package checker

import (
	"context"
	"testing"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestRecordDispatchIdentitiesExtraction(t *testing.T) {
	h := &Handler{}
	id := uuid.New()
	h.recordDispatchIdentities("t1", []model.Node{
		{ID: id, Raw: `{"server":"raw.example","servername":"sni.example"}`, Server: "col.example", Port: 443, Protocol: "vless"},
	})
	want := RegionIdentity{RawServer: "raw.example", SNI: "sni.example", Port: 443, Protocol: "vless"}
	if got, ok := h.dispatchIdentityFor("t1", id); !ok || got != want {
		t.Fatalf("identity = %#v, %v; want %#v", got, ok, want)
	}

	tests := []struct {
		raw  string
		want RegionIdentity
	}{
		{`{"server":"","sni":"only-sni.example"}`, RegionIdentity{RawServer: "col.example", SNI: "only-sni.example", Port: 443, Protocol: "vless"}},
		{`invalid`, RegionIdentity{RawServer: "col.example", Port: 443, Protocol: "vless"}},
	}
	for _, tt := range tests {
		id := uuid.New()
		h.recordDispatchIdentities("t1", []model.Node{{ID: id, Raw: tt.raw, Server: "col.example", Port: 443, Protocol: "vless"}})
		if got, ok := h.dispatchIdentityFor("t1", id); !ok || got != tt.want {
			t.Errorf("raw %q identity = %#v, %v; want %#v", tt.raw, got, ok, tt.want)
		}
	}
}

func TestOnlyKnownNodesPrefersDispatchIdentity(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:"+uuid.NewString()+"?mode=memory&cache=shared"), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.Exec(`CREATE TABLE nodes (
		id TEXT PRIMARY KEY, raw TEXT NOT NULL, server TEXT NOT NULL,
		port INTEGER NOT NULL, protocol TEXT NOT NULL
	)`).Error; err != nil {
		t.Fatal(err)
	}
	id := uuid.New()
	if err := db.Exec(`INSERT INTO nodes (id, raw, server, port, protocol) VALUES (?, ?, ?, ?, ?)`,
		id.String(), `{"server":"new.example"}`, "new.example", 443, "vless").Error; err != nil {
		t.Fatal(err)
	}
	h := &Handler{db: db}
	h.recordDispatchIdentities("t1", []model.Node{{ID: id, Raw: `{"server":"old.example"}`, Server: "old.example", Port: 443, Protocol: "vless"}})
	result := []api.CheckResult{{NodeId: openapi_types.UUID(id)}}
	_, identities, err := h.onlyKnownNodes(context.Background(), "t1", result)
	if err != nil {
		t.Fatal(err)
	}
	old := RegionIdentity{RawServer: "old.example", Port: 443, Protocol: "vless"}
	if identities[id] != old {
		t.Fatalf("dispatch identity = %#v; want %#v", identities[id], old)
	}
	_, identities, err = h.onlyKnownNodes(context.Background(), "other", result)
	if err != nil {
		t.Fatal(err)
	}
	newIdentity := RegionIdentity{RawServer: "new.example", Port: 443, Protocol: "vless"}
	if identities[id] != newIdentity {
		t.Fatalf("fallback identity = %#v; want %#v", identities[id], newIdentity)
	}
}

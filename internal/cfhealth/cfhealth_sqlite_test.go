package cfhealth

import (
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func TestComputeAccountByHostSQLite(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Node{}); err != nil {
		t.Fatal(err)
	}
	nodes := []map[string]any{
		{"id": uuid.New(), "hash": "hash-1", "protocol": "vless", "server": "192.0.2.1", "raw": `{"servername":"EDGE.Worker.Example.com"}`},
		{"id": uuid.New(), "hash": "hash-2", "protocol": "vless", "server": "192.0.2.2", "raw": `{"servername":"notworker.example.com","name":"worker.example.com"}`},
		{"id": uuid.New(), "hash": "hash-3", "protocol": "vless", "server": "192.0.2.3", "raw": `{"servername":"worker.example.com"`},
	}
	if err := db.Model(&model.Node{}).Create(nodes).Error; err != nil {
		t.Fatal(err)
	}
	_, _, total, err := ComputeAccount(db, uuid.Nil, "https://worker.example.com/path")
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 {
		t.Fatalf("matched %d nodes, want only the servername subdomain", total)
	}
}

package checkqueue

import (
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// reaudit4 backend M3 / storage L2: ImportPending prunes unleased dead
// rows (archived/deleted nodes) before merging so they cannot consume
// the capacity the legacy queue migrates into; leased dead rows stay
// for their run's ack accounting.
func TestImportPendingPrunesUnleasedDeadRows(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:"+uuid.NewString()+"?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	if err := db.AutoMigrate(&model.Node{}, &model.Config{}, &model.UrgentCheck{}); err != nil {
		t.Fatal(err)
	}
	liveID, deadID, leasedDeadID := uuid.New(), uuid.New(), uuid.New()
	if err := db.Create(&model.Node{ID: liveID, Hash: "hash-live", Server: "192.0.2.1", Protocol: "vless"}).Error; err != nil {
		t.Fatal(err)
	}
	lease := time.Now().UTC().Add(time.Hour)
	rows := []model.UrgentCheck{
		{NodeID: deadID},
		{NodeID: leasedDeadID, LeaseUntil: &lease},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Config{Key: Key, Value: liveID.String()}).Error; err != nil {
		t.Fatal(err)
	}
	if err := ImportPending(db); err != nil {
		t.Fatal(err)
	}
	var got []uuid.UUID
	if err := db.Model(&model.UrgentCheck{}).Pluck("node_id", &got).Error; err != nil {
		t.Fatal(err)
	}
	present := map[uuid.UUID]bool{}
	for _, id := range got {
		present[id] = true
	}
	if present[deadID] {
		t.Fatal("unleased dead row survived import prune")
	}
	if !present[leasedDeadID] {
		t.Fatal("leased dead row pruned; ack accounting would break")
	}
	if !present[liveID] {
		t.Fatal("legacy live id not imported")
	}
	var legacy int64
	if err := db.Model(&model.Config{}).Where("key = ?", Key).Count(&legacy).Error; err != nil {
		t.Fatal(err)
	}
	if legacy != 0 {
		t.Fatal("legacy config row not deleted after import")
	}
}

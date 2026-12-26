package fetcher

import (
	"net/http"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func addCapacityFillers(t *testing.T, db *gorm.DB, count int) []uuid.UUID {
	t.Helper()
	ids := make([]uuid.UUID, count)
	rows := make([]model.FetchInbox, count)
	now := time.Now()
	for i := range rows {
		id := uuid.New()
		ids[i] = id
		source := uuid.New()
		key := "capacity-filler-" + id.String()
		rows[i] = model.FetchInbox{
			ID: id, CreatedAt: now, SourceID: &source, DedupeKey: &key,
			Payload: []byte(`{}`), NextAttemptAt: now, QueuePosition: int64(i + 1),
		}
	}
	if err := db.CreateInBatches(&rows, 500).Error; err != nil {
		t.Fatal(err)
	}
	return ids
}

func deleteCapacityFillers(t *testing.T, db *gorm.DB, ids []uuid.UUID) {
	t.Helper()
	if err := db.Where("id IN ?", ids).Delete(&model.FetchInbox{}).Error; err != nil {
		t.Fatal(err)
	}
}

func TestCapacityDeferredPendingRecoveryWholeBatchRetry(t *testing.T) {
	db, src, r, x, y := f03Setup(t)
	fill := addCapacityFillers(t, db, inboxPendingLimit-2)
	f03Post(t, r, http.StatusServiceUnavailable, `"processed":2`, x, y, x)
	f03Post(t, r, http.StatusServiceUnavailable, `"deferred":3`, x, y, x)
	deleteCapacityFillers(t, db, fill)
	f03Post(t, r, http.StatusOK, `"processed":1`, x, y, x)
	rows := f03Order(t, db, src)
	if len(rows) != 3 || !f03IsX(rows[0]) || f03IsX(rows[1]) || !f03IsX(rows[2]) {
		t.Fatalf("unexpected recovery queue: %#v", rows)
	}
	if rows[0].DedupeKey != nil || rows[1].DedupeKey == nil || rows[2].DedupeKey == nil {
		t.Fatalf("unexpected recovery dedupe keys: %#v", rows)
	}
	f03Post(t, r, http.StatusOK, `"processed":0`, x, y, x)
	if got := len(f03Order(t, db, src)); got != 3 {
		t.Fatalf("queue rows after retransmit = %d, want 3", got)
	}
}

func TestCapacityDeferredTombstoneRecoveryWholeBatchRetry(t *testing.T) {
	db, src, r, x, y := f03Setup(t)
	f03Post(t, r, http.StatusOK, `"processed":2`, x, y)
	fill := addCapacityFillers(t, db, inboxPendingLimit-2)
	f03Post(t, r, http.StatusServiceUnavailable, `"deferred":3`, x, y, x)
	now := time.Now()
	if err := db.Model(&model.FetchInbox{}).Where("source_id = ?", src).Update("processed_at", now).Error; err != nil {
		t.Fatal(err)
	}
	deleteCapacityFillers(t, db, fill)
	f03Post(t, r, http.StatusOK, `"processed":1`, x, y, x)
	f03Post(t, r, http.StatusOK, `"processed":0`, x, y, x)
	if got := len(f03Order(t, db, src)); got != 3 {
		t.Fatalf("queue rows after tombstone recovery = %d, want 3", got)
	}
}

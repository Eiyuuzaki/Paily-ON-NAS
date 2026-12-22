package fetcher

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func r11MarkProcessed(t *testing.T, db *gorm.DB, id uuid.UUID, at time.Time) {
	t.Helper()
	if err := db.Model(&model.FetchInbox{}).
		Where("id = ?", id).
		Update("processed_at", at).Error; err != nil {
		t.Fatal(err)
	}
}

// R11-1: a pending later snapshot for the same source is intervening,
// so a recovery payload A is admitted even while B is still pending.
func TestPostResultsPendingInterveningAdmitsRecovery(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := r10FetcherDB(t)
	srcID := uuid.New()
	if err := db.Create(&model.Source{
		ID: srcID, Type: "subscribe", Content: "https://example.invalid/sub",
		ContentHash: "hash-a", Status: "active",
	}).Error; err != nil {
		t.Fatal(err)
	}
	h := NewHandler(nil, nil, nil, nil, db)
	r := gin.New()
	r.POST("/results", h.PostResults)

	success := `{"results":[{"source_id":"` + srcID.String() + `","success":true,"node_count":1,"nodes":[{"type":"http","server":"node.invalid","port":443}]}]}`
	failure := `{"results":[{"source_id":"` + srcID.String() + `","success":false,"node_count":0}]}`

	w := postFetchResults(t, r, success)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"processed":1`) {
		t.Fatalf("POST status=%d body=%s", w.Code, w.Body.String())
	}
	var first model.FetchInbox
	if err := db.Where("source_id = ?", srcID).Take(&first).Error; err != nil {
		t.Fatal(err)
	}
	r11MarkProcessed(t, db, first.ID, time.Now())

	w = postFetchResults(t, r, failure)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"processed":1`) {
		t.Fatalf("POST status=%d body=%s", w.Code, w.Body.String())
	}
	var second model.FetchInbox
	if err := db.Where("source_id = ? AND id <> ?", srcID, first.ID).Take(&second).Error; err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(-time.Minute)
	if err := db.Model(&model.FetchInbox{}).Where("id = ?", first.ID).
		Update("created_at", base).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.FetchInbox{}).Where("id = ?", second.ID).
		Update("created_at", base.Add(time.Second)).Error; err != nil {
		t.Fatal(err)
	}

	w = postFetchResults(t, r, success)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"processed":1`) {
		t.Fatalf("POST status=%d body=%s", w.Code, w.Body.String())
	}
}

// R11-2: rows admitted in the same batch share CreatedAt, so a processed
// sibling does not make a whole-batch retry look like a recovery.
func TestPostResultsSameCreatedAtInterveningDiscardsBatchRetry(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := r10FetcherDB(t)
	srcID := uuid.New()
	if err := db.Create(&model.Source{
		ID: srcID, Type: "subscribe", Content: "https://example.invalid/sub",
		ContentHash: "hash-a", Status: "active",
	}).Error; err != nil {
		t.Fatal(err)
	}
	h := NewHandler(nil, nil, nil, nil, db)
	r := gin.New()
	r.POST("/results", h.PostResults)

	batch := `{"results":[{"source_id":"` + srcID.String() + `","success":true,"node_count":1,"nodes":[{"type":"http","server":"node.invalid","port":443}]},{"source_id":"` + srcID.String() + `","success":false,"node_count":0}]}`
	w := postFetchResults(t, r, batch)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"processed":2`) {
		t.Fatalf("POST status=%d body=%s", w.Code, w.Body.String())
	}
	var rows []model.FetchInbox
	if err := db.Where("source_id = ?", srcID).Order("queue_position").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("inbox rows = %d, want 2", len(rows))
	}
	// Process the siblings at different times; only CreatedAt marks them
	// as part of the same admission batch.
	r11MarkProcessed(t, db, rows[0].ID, time.Now())
	r11MarkProcessed(t, db, rows[1].ID, time.Now().Add(time.Minute))

	w = postFetchResults(t, r, batch)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"processed":0`) {
		t.Fatalf("POST status=%d body=%s", w.Code, w.Body.String())
	}
	var count int64
	if err := db.Model(&model.FetchInbox{}).Where("source_id = ?", srcID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("inbox rows = %d, want 2", count)
	}
}

// R11-3: capacity is checked before a tombstone is retired, so a deferred
// payload keeps its dedupe key and cannot be re-ingested on retry.
func TestPostResultsCapacityDefersWithoutClearingTombstone(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := r10FetcherDB(t)
	srcID := uuid.New()
	otherID := uuid.New()
	for _, id := range []uuid.UUID{srcID, otherID} {
		if err := db.Create(&model.Source{
			ID: id, Type: "subscribe", Content: "https://example.invalid/sub",
			ContentHash: "hash-a", Status: "active",
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	h := NewHandler(nil, nil, nil, nil, db)
	r := gin.New()
	r.POST("/results", h.PostResults)

	success := `{"results":[{"source_id":"` + srcID.String() + `","success":true,"node_count":1,"nodes":[{"type":"http","server":"node.invalid","port":443}]}]}`
	w := postFetchResults(t, r, success)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"processed":1`) {
		t.Fatalf("POST status=%d body=%s", w.Code, w.Body.String())
	}
	var original model.FetchInbox
	if err := db.Where("source_id = ?", srcID).Take(&original).Error; err != nil {
		t.Fatal(err)
	}
	r11MarkProcessed(t, db, original.ID, time.Now().Add(-2*inboxTombstoneWindow))

	const fillerBatch = 1000
	fillers := make([]model.FetchInbox, int(inboxPendingLimit))
	fillAt := time.Now()
	for i := range fillers {
		fillers[i] = model.FetchInbox{
			ID:            uuid.New(),
			CreatedAt:     fillAt,
			SourceID:      &otherID,
			Payload:       []byte(`{}`),
			QueuePosition: int64(i + 2),
			NextAttemptAt: fillAt,
		}
	}
	if err := db.CreateInBatches(&fillers, fillerBatch).Error; err != nil {
		t.Fatal(err)
	}

	w = postFetchResults(t, r, success)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"deferred":1`) {
		t.Fatalf("POST status=%d body=%s", w.Code, w.Body.String())
	}
	var after model.FetchInbox
	if err := db.Where("id = ?", original.ID).Take(&after).Error; err != nil {
		t.Fatal(err)
	}
	if after.DedupeKey == nil {
		t.Fatal("deferred payload lost its dedupe key tombstone")
	}
}

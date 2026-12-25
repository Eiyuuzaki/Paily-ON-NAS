package fetcher

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/rs/zerolog"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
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

// A full inbox must still accept whole-batch retries of already-pending rows
// with 200 processed:0, using bounded chunked SELECTs rather than deferring all.
func TestPostResultsFullInboxPendingRetryReturns200WithBoundedSelects(t *testing.T) {
	gin.SetMode(gin.TestMode)
	prevLevel := zerolog.GlobalLevel()
	zerolog.SetGlobalLevel(zerolog.Disabled)
	t.Cleanup(func() { zerolog.SetGlobalLevel(prevLevel) })
	db := r10FetcherDB(t)
	srcID := uuid.New()
	if err := db.Create(&model.Source{
		ID: srcID, Type: "subscribe", Content: "https://example.invalid/sub",
		ContentHash: "hash-a", Status: "active",
	}).Error; err != nil {
		t.Fatal(err)
	}

	const batchCount = 1200 // >1000 so all-duplicate probing spans multiple chunks
	payloads := make([]string, batchCount)
	fillers := make([]model.FetchInbox, 0, inboxPendingLimit)
	fillAt := time.Now()
	for i := 0; i < batchCount; i++ {
		ch := fmt.Sprintf("dup-%d", i)
		payload, err := json.Marshal(api.FetchResult{
			SourceId:    openapi_types.UUID(srcID),
			Success:     false,
			ContentHash: &ch,
		})
		if err != nil {
			t.Fatal(err)
		}
		payloads[i] = string(payload)
		key := inboxDedupeKey(payload)
		fillers = append(fillers, model.FetchInbox{
			ID: uuid.New(), CreatedAt: fillAt, SourceID: &srcID,
			Payload: payload, DedupeKey: &key, QueuePosition: int64(i + 1), NextAttemptAt: fillAt,
		})
	}
	for i := batchCount; i < inboxPendingLimit; i++ {
		fillers = append(fillers, model.FetchInbox{
			ID: uuid.New(), CreatedAt: fillAt, SourceID: &srcID,
			Payload: []byte(`{"success":false}`), QueuePosition: int64(i + 1), NextAttemptAt: fillAt,
		})
	}
	if err := db.CreateInBatches(&fillers, 500).Error; err != nil {
		t.Fatal(err)
	}

	var selects atomic.Int64
	cdb := db.Session(&gorm.Session{Logger: selectCountLogger{Interface: logger.Discard, count: &selects}})
	h := NewHandler(nil, nil, nil, nil, cdb)
	r := gin.New()
	r.POST("/results", h.PostResults)

	selects.Store(0)
	w := postFetchResults(t, r, `{"results":[`+strings.Join(payloads, ",")+`]}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"processed":0`) {
		t.Fatalf("pending retry against full inbox status=%d body=%s, want 200 processed:0", w.Code, w.Body.String())
	}
	if got := selects.Load(); got < 3 || got > 4 {
		t.Fatalf("1200 pending duplicates on full inbox issued %d SELECTs, want 3 chunked (count + 2 IN)", got)
	}

	// Mixed batch containing genuinely new work still defers quickly on full inbox.
	selects.Store(0)
	w = postFetchResults(t, r, `{"results":[`+payloads[0]+`,{"source_id":"`+srcID.String()+`","success":false,"content_hash":"brand-new"}]}`)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("mixed batch against full inbox status=%d body=%s, want 503", w.Code, w.Body.String())
	}
	if got := selects.Load(); got > 4 {
		t.Fatalf("mixed full-inbox batch issued %d SELECTs, want <= 4", got)
	}
}

// [A,B,A] in one request with A holding a live tombstone: the first A is a
// tombstone duplicate, B is admitted, and the third A is a recovery after B.
// Contrast [A,A] without intervening B: both A occurrences stay discarded.
func TestPostResultsBatchTombstoneInterveningSemantics(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name      string
		withB     bool
		wantBody  string
		wantTotal int64
	}{
		{name: "A B A admits recovery A after B", withB: true, wantBody: `"processed":2`, wantTotal: 3},
		{name: "A A without intervening stays duplicate", withB: false, wantBody: `"processed":0`, wantTotal: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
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

			itemA := `{"source_id":"` + srcID.String() + `","success":true,"node_count":1,"nodes":[{"type":"http","server":"node.invalid","port":443}]}`
			itemB := `{"source_id":"` + srcID.String() + `","success":false,"node_count":0}`

			w := postFetchResults(t, r, `{"results":[`+itemA+`]}`)
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"processed":1`) {
				t.Fatalf("seed A status=%d body=%s", w.Code, w.Body.String())
			}
			var seed model.FetchInbox
			if err := db.Where("source_id = ?", srcID).Take(&seed).Error; err != nil {
				t.Fatal(err)
			}
			r11MarkProcessed(t, db, seed.ID, time.Now())
			base := time.Now().Add(-time.Minute)
			if err := db.Model(&model.FetchInbox{}).Where("id = ?", seed.ID).
				Update("created_at", base).Error; err != nil {
				t.Fatal(err)
			}

			batch := `{"results":[` + itemA + `,` + itemA + `]}`
			if tc.withB {
				batch = `{"results":[` + itemA + `,` + itemB + `,` + itemA + `]}`
			}
			w = postFetchResults(t, r, batch)
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), tc.wantBody) {
				t.Fatalf("batch status=%d body=%s, want 200 %s", w.Code, w.Body.String(), tc.wantBody)
			}
			var total, pending int64
			if err := db.Model(&model.FetchInbox{}).Where("source_id = ?", srcID).Count(&total).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Model(&model.FetchInbox{}).Where("source_id = ? AND processed_at IS NULL", srcID).Count(&pending).Error; err != nil {
				t.Fatal(err)
			}
			if total != tc.wantTotal {
				t.Fatalf("total inbox rows = %d, want %d (pending=%d)", total, tc.wantTotal, pending)
			}
		})
	}
}

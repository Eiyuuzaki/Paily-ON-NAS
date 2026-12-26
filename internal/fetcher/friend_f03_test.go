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

// F03: a pending snapshot superseded by an intervening same-source result
// must be re-admitted when it recurs, so X, Y, X drains to X instead of Y.
func f03Setup(t *testing.T) (*gorm.DB, uuid.UUID, *gin.Engine, string, string) {
	t.Helper()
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
	x := `{"source_id":"` + srcID.String() + `","success":true,"node_count":1,"nodes":[{"type":"http","server":"node.invalid","port":443}]}`
	y := `{"source_id":"` + srcID.String() + `","success":false,"node_count":0}`
	return db, srcID, r, x, y
}

func f03Post(t *testing.T, r *gin.Engine, wantCode int, wantBody string, items ...string) {
	t.Helper()
	w := postFetchResults(t, r, `{"results":[`+strings.Join(items, ",")+`]}`)
	if w.Code != wantCode || !strings.Contains(w.Body.String(), wantBody) {
		t.Fatalf("POST status=%d body=%s, want %d containing %s", w.Code, w.Body.String(), wantCode, wantBody)
	}
}

func f03Order(t *testing.T, db *gorm.DB, srcID uuid.UUID) []model.FetchInbox {
	t.Helper()
	var rows []model.FetchInbox
	if err := db.Where("source_id = ?", srcID).Order("queue_position").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	return rows
}

func f03IsX(row model.FetchInbox) bool {
	return strings.Contains(string(row.Payload), "node.invalid")
}

func TestPostResultsPendingRecoveryReadmitted(t *testing.T) {
	db, srcID, r, x, y := f03Setup(t)
	f03Post(t, r, http.StatusOK, `"processed":1`, x)
	f03Post(t, r, http.StatusOK, `"processed":1`, y)
	f03Post(t, r, http.StatusOK, `"processed":1`, x)

	rows := f03Order(t, db, srcID)
	if len(rows) != 3 {
		t.Fatalf("inbox rows = %d, want 3", len(rows))
	}
	if !f03IsX(rows[0]) || f03IsX(rows[1]) || !f03IsX(rows[2]) {
		t.Fatalf("queue order is not X,Y,X: %s | %s | %s", rows[0].Payload, rows[1].Payload, rows[2].Payload)
	}
	for _, row := range rows {
		if row.ProcessedAt != nil {
			t.Fatal("row unexpectedly processed")
		}
	}
	if rows[0].DedupeKey != nil {
		t.Fatal("superseded pending X kept its dedupe key")
	}
	if rows[2].DedupeKey == nil {
		t.Fatal("recovery X has no dedupe key")
	}
	// A further retransmit of X with nothing intervening still dedupes.
	f03Post(t, r, http.StatusOK, `"processed":0`, x)
}

func TestPostResultsPendingRetransmitDiscarded(t *testing.T) {
	db, srcID, r, x, _ := f03Setup(t)
	f03Post(t, r, http.StatusOK, `"processed":1`, x)
	f03Post(t, r, http.StatusOK, `"processed":0`, x)
	if rows := f03Order(t, db, srcID); len(rows) != 1 {
		t.Fatalf("inbox rows = %d, want 1", len(rows))
	}
}

func TestPostResultsBatchRecoverySequence(t *testing.T) {
	db, srcID, r, x, y := f03Setup(t)
	f03Post(t, r, http.StatusOK, `"processed":3`, x, y, x)
	rows := f03Order(t, db, srcID)
	if len(rows) != 3 || !f03IsX(rows[0]) || f03IsX(rows[1]) || !f03IsX(rows[2]) {
		t.Fatalf("batch [X,Y,X] rows = %d, want 3 in X,Y,X order", len(rows))
	}
	if rows[0].DedupeKey != nil || rows[2].DedupeKey == nil {
		t.Fatal("batch recovery did not retire the first X dedupe key")
	}
}

func TestPostResultsBatchDuplicateSequence(t *testing.T) {
	db, srcID, r, x, _ := f03Setup(t)
	f03Post(t, r, http.StatusOK, `"processed":1`, x, x)
	if rows := f03Order(t, db, srcID); len(rows) != 1 {
		t.Fatalf("inbox rows = %d, want 1", len(rows))
	}
}

func TestPostResultsWholeBatchRetryDiscarded(t *testing.T) {
	db, srcID, r, x, y := f03Setup(t)
	f03Post(t, r, http.StatusOK, `"processed":2`, x, y)
	f03Post(t, r, http.StatusOK, `"processed":0`, x, y)
	if rows := f03Order(t, db, srcID); len(rows) != 2 {
		t.Fatalf("inbox rows = %d, want 2", len(rows))
	}
}

// X and Y admitted in one batch share created_at; queue_position must
// still order them so a later X counts as recovery.
func TestPostResultsEqualTimestampPendingRecovery(t *testing.T) {
	db, srcID, r, x, y := f03Setup(t)
	f03Post(t, r, http.StatusOK, `"processed":2`, x, y)
	rows := f03Order(t, db, srcID)
	if len(rows) != 2 || !rows[0].CreatedAt.Equal(rows[1].CreatedAt) {
		t.Fatalf("fixture rows = %d, created_at equal = %v", len(rows),
			len(rows) == 2 && rows[0].CreatedAt.Equal(rows[1].CreatedAt))
	}
	f03Post(t, r, http.StatusOK, `"processed":1`, x)
	if rows := f03Order(t, db, srcID); len(rows) != 3 {
		t.Fatalf("inbox rows = %d, want 3", len(rows))
	}
}

// Against a full inbox, a superseded pending X is genuinely new work
// (503 deferred), while the latest Y remains a duplicate (200).
func TestPostResultsFullInboxPendingRecoveryDeferred(t *testing.T) {
	db, _, r, x, y := f03Setup(t)
	f03Post(t, r, http.StatusOK, `"processed":2`, x, y)

	otherID := uuid.New()
	now := time.Now()
	fillers := make([]model.FetchInbox, 0, inboxPendingLimit)
	for i := 0; i < inboxPendingLimit-2; i++ {
		fillers = append(fillers, model.FetchInbox{
			ID: uuid.New(), CreatedAt: now, SourceID: &otherID,
			Payload: []byte(`{}`), QueuePosition: int64(i + 3), NextAttemptAt: now,
		})
	}
	if err := db.CreateInBatches(&fillers, 1000).Error; err != nil {
		t.Fatal(err)
	}

	f03Post(t, r, http.StatusServiceUnavailable, `"deferred":1`, x)
	f03Post(t, r, http.StatusOK, `"processed":0`, y)
	f03Post(t, r, http.StatusOK, `"processed":0`, x, y)
}

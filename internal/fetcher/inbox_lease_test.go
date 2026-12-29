package fetcher

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func openInboxSQLitePair(t *testing.T) (*gorm.DB, *gorm.DB) {
	t.Helper()
	path := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "inbox.db")) + "?_pragma=busy_timeout(10000)"
	dsn := path
	open := func() *gorm.DB {
		db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{Logger: logger.Discard})
		if err != nil {
			t.Fatal(err)
		}
		sqlDB, err := db.DB()
		if err != nil {
			t.Fatal(err)
		}
		sqlDB.SetMaxOpenConns(4)
		t.Cleanup(func() { _ = sqlDB.Close() })
		return db
	}
	db1 := open()
	if err := db1.Exec("PRAGMA journal_mode=WAL").Error; err != nil {
		t.Fatal(err)
	}
	if err := db1.AutoMigrate(&model.FetchInbox{}); err != nil {
		t.Fatal(err)
	}
	return db1, open()
}

func TestFetchInboxLeaseColumnsAutoMigrate(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "migrate.db")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.Exec(`CREATE TABLE fetch_inbox (id uuid PRIMARY KEY, processed_at datetime)`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.FetchInbox{}); err != nil {
		t.Fatal(err)
	}
	for _, col := range []string{"processing_owner", "processing_until"} {
		if !db.Migrator().HasColumn(&model.FetchInbox{}, col) {
			t.Fatalf("AutoMigrate did not add %s", col)
		}
	}
}

func TestInboxConcurrentInstancesDoNotBothEnterProcessOne(t *testing.T) {
	db1, db2 := openInboxSQLitePair(t)
	for round := 0; round < 3; round++ {
		rowID := uuid.New()
		now := time.Now()
		if err := db1.Create(&model.FetchInbox{
			ID: rowID, CreatedAt: now, Payload: []byte(`{"success":false}`),
			NextAttemptAt: now, QueuePosition: int64(round + 1),
		}).Error; err != nil {
			t.Fatal(err)
		}

		var calls, current, maxConcurrent atomic.Int32
		workerFn := func(_ context.Context, _ uuid.UUID, _ api.FetchResult) error {
			calls.Add(1)
			cur := current.Add(1)
			for {
				prev := maxConcurrent.Load()
				if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(40 * time.Millisecond)
			current.Add(-1)
			return nil
		}
		rebuild1, rebuild2 := &inboxTestRebuildTrigger{}, &inboxTestRebuildTrigger{}
		h1 := NewHandler(nil, nil, rebuild1, nil, db1)
		h2 := NewHandler(nil, nil, rebuild2, nil, db2)
		h1.processOneFn = workerFn
		h2.processOneFn = workerFn

		start := make(chan struct{})
		errCh := make(chan error, 2)
		var wg sync.WaitGroup
		for _, h := range []*Handler{h1, h2} {
			wg.Add(1)
			go func(h *Handler) {
				defer wg.Done()
				<-start
				for {
					more, err := h.processInboxNext(context.Background())
					if err != nil {
						errCh <- err
						return
					}
					if !more {
						return
					}
				}
			}(h)
		}
		close(start)
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Fatal("concurrent inbox workers did not finish")
		}
		close(errCh)
		for err := range errCh {
			t.Fatal(err)
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("round %d: processOne side effects ran %d times, want 1", round, got)
		}
		if got := maxConcurrent.Load(); got > 1 {
			t.Fatalf("round %d: %d concurrent processOne executions for one row", round, got)
		}
		if rebuild1.calls+rebuild2.calls != 1 {
			t.Fatalf("rebuild calls = %d, want 1", rebuild1.calls+rebuild2.calls)
		}
		var row model.FetchInbox
		if err := db1.First(&row, "id = ?", rowID).Error; err != nil {
			t.Fatal(err)
		}
		if row.ProcessedAt == nil || row.ProcessingOwner != "" || row.ProcessingUntil != nil {
			t.Fatalf("completed row did not release claim cleanly: %+v", row)
		}
	}
}

func TestInboxStaleOwnerCannotCompleteOrBackoffAfterTakeover(t *testing.T) {
	for _, tc := range []struct {
		name      string
		workError error
	}{
		{name: "stale success cannot mark processed", workError: nil},
		{name: "stale failure cannot overwrite retry state", workError: errors.New("stale failure")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := r10FetcherDB(t)
			ctx := context.Background()
			rebuild := &inboxTestRebuildTrigger{}
			rowID := uuid.New()
			now := time.Now()
			if err := db.Create(&model.FetchInbox{
				ID: rowID, CreatedAt: now, Payload: []byte(`{"success":false}`), NextAttemptAt: now,
			}).Error; err != nil {
				t.Fatal(err)
			}
			otherOwner := uuid.NewString()
			h := NewHandler(nil, nil, rebuild, nil, db)
			h.processOneFn = func(ctx context.Context, id uuid.UUID, _ api.FetchResult) error {
				// Simulate lease expiry and takeover by another instance while
				// this worker is still inside processOne's side-effect section.
				if err := db.WithContext(ctx).Model(&model.FetchInbox{}).Where("id = ?", id).
					Updates(map[string]any{
						"processing_owner": otherOwner,
						"processing_until": time.Now().Add(time.Minute),
						"attempts":         2,
					}).Error; err != nil {
					return err
				}
				return tc.workError
			}

			more, err := h.processInboxNext(ctx)
			if !more {
				t.Fatal("processInboxNext more=false, want claimed row")
			}
			if tc.workError == nil && err != nil {
				t.Fatalf("stale completion should be a quiet no-op: %v", err)
			}
			if tc.workError != nil && err == nil {
				t.Fatal("processOne error should still be reported to the worker")
			}
			var row model.FetchInbox
			if err := db.First(&row, "id = ?", rowID).Error; err != nil {
				t.Fatal(err)
			}
			if row.ProcessedAt != nil {
				t.Fatal("stale owner marked a row processed after takeover")
			}
			if row.ProcessingOwner != otherOwner {
				t.Fatalf("owner = %q, want takeover owner %q", row.ProcessingOwner, otherOwner)
			}
			if row.Attempts != 2 {
				t.Fatalf("stale retry overwrote attempts: got %d, want 2", row.Attempts)
			}
			if rebuild.calls != 0 {
				t.Fatalf("stale completion triggered %d rebuilds", rebuild.calls)
			}
		})
	}
}

func TestInboxClaimRechecksAttemptAndRetryTime(t *testing.T) {
	for _, tc := range []struct {
		name     string
		attempts int
		delay    time.Duration
		claim    bool
	}{
		{"new backoff", 1, time.Hour, false},
		{"rescheduled without increment", 0, time.Hour, false},
		{"new attempt already due", 1, -time.Minute, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := openInboxSQLitePair(t)
			now := time.Now()
			id := uuid.New()
			if err := a.Create(&model.FetchInbox{ID: id, CreatedAt: now, NextAttemptAt: now.Add(-time.Minute), QueuePosition: 1, Payload: []byte("{}")}).Error; err != nil {
				t.Fatal(err)
			}
			// Let another worker reschedule the row between SELECT and claim.
			changed := false
			err := b.Callback().Query().After("gorm:query").Register("test:move_retry", func(tx *gorm.DB) {
				if changed || tx.Statement.Table != "fetch_inbox" || tx.RowsAffected != 1 {
					return
				}
				changed = true
				if err := a.Model(&model.FetchInbox{}).Where("id = ?", id).Updates(map[string]any{
					// A writer from an earlier deployment may use another offset.
					"attempts": tc.attempts, "next_attempt_at": now.Add(tc.delay).In(time.FixedZone("west", -10*3600)),
				}).Error; err != nil {
					t.Fatal(err)
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			h := NewHandler(nil, nil, nil, nil, b)
			got, owner, claimed, err := h.claimInboxNext(t.Context())
			if err != nil || !changed || claimed != tc.claim || (claimed && got.Attempts != tc.attempts) {
				t.Fatalf("changed=%v claimed=%v attempts=%d err=%v", changed, claimed, got.Attempts, err)
			}
			var stored model.FetchInbox
			if err := a.First(&stored, "id = ?", id).Error; err != nil {
				t.Fatal(err)
			}
			if (stored.ProcessingUntil != nil) != claimed || stored.ProcessingOwner != owner || stored.Attempts != tc.attempts {
				t.Fatal("claim left inconsistent lease or retry state")
			}
		})
	}
}

func TestInboxLeasedHeadBlocksSameSourceNotOthers(t *testing.T) {
	db := r10FetcherDB(t)
	ctx := context.Background()
	now := time.Now()
	srcA, srcB := uuid.New(), uuid.New()
	future := now.Add(time.Minute).In(time.FixedZone("west", -10*3600))
	row1 := model.FetchInbox{ID: uuid.New(), CreatedAt: now, SourceID: &srcA, QueuePosition: 1, Payload: []byte(`{"success":false}`), NextAttemptAt: now, ProcessingOwner: uuid.NewString(), ProcessingUntil: &future}
	row2 := model.FetchInbox{ID: uuid.New(), CreatedAt: now, SourceID: &srcA, QueuePosition: 2, Payload: []byte(`{"success":false}`), NextAttemptAt: now}
	row3 := model.FetchInbox{ID: uuid.New(), CreatedAt: now, SourceID: &srcB, QueuePosition: 3, Payload: []byte(`{"success":false}`), NextAttemptAt: now}
	for _, row := range []*model.FetchInbox{&row1, &row2, &row3} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	var order []uuid.UUID
	h := NewHandler(nil, nil, nil, nil, db)
	h.processOneFn = func(_ context.Context, id uuid.UUID, _ api.FetchResult) error {
		order = append(order, id)
		return nil
	}
	if more, err := h.processInboxNext(ctx); !more || err != nil {
		t.Fatalf("more=%v err=%v", more, err)
	}
	if len(order) != 1 || order[0] != row3.ID {
		t.Fatalf("first picked %v, want other-source %s", order, row3.ID)
	}
	// While source A's head lease is live, source A has nothing claimable.
	if more, err := h.processInboxNext(ctx); more || err != nil {
		t.Fatalf("leased head leaked: more=%v err=%v", more, err)
	}
	// Once the lease expires, A's head drains before A's second row.
	past := time.Now().Add(-time.Second)
	if err := db.Model(&model.FetchInbox{}).Where("id = ?", row1.ID).Update("processing_until", &past).Error; err != nil {
		t.Fatal(err)
	}
	for _, want := range []uuid.UUID{row1.ID, row2.ID} {
		if more, err := h.processInboxNext(ctx); !more || err != nil {
			t.Fatalf("drain more=%v err=%v", more, err)
		}
		if order[len(order)-1] != want {
			t.Fatalf("order got %s, want %s", order[len(order)-1], want)
		}
	}
}

func TestDrainInboxContinuesAfterRetryableError(t *testing.T) {
	db := r10FetcherDB(t)
	now := time.Now()
	srcA, srcB := uuid.New(), uuid.New()
	rowA := model.FetchInbox{ID: uuid.New(), CreatedAt: now, SourceID: &srcA, QueuePosition: 1, Payload: []byte(`{"success":false}`), NextAttemptAt: now}
	rowB := model.FetchInbox{ID: uuid.New(), CreatedAt: now, SourceID: &srcB, QueuePosition: 2, Payload: []byte(`{"success":false}`), NextAttemptAt: now}
	for _, row := range []*model.FetchInbox{&rowA, &rowB} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	h := NewHandler(nil, nil, nil, nil, db)
	h.processOneFn = func(_ context.Context, id uuid.UUID, _ api.FetchResult) error {
		if id == rowA.ID {
			return errors.New("transient failure")
		}
		return nil
	}
	done := make(chan struct{})
	go func() { h.drainInbox(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("drainInbox stalled on a retryable row")
	}
	var gotA, gotB model.FetchInbox
	if err := db.First(&gotA, "id = ?", rowA.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&gotB, "id = ?", rowB.ID).Error; err != nil {
		t.Fatal(err)
	}
	if gotA.ProcessedAt != nil || gotA.Attempts != 1 || !gotA.NextAttemptAt.After(time.Now()) {
		t.Fatalf("failed row was not backed off: %+v", gotA)
	}
	if gotB.ProcessedAt == nil {
		t.Fatal("other source was blocked behind failed row")
	}
}

type selectCountLogger struct {
	logger.Interface
	count *atomic.Int64
}

func (l selectCountLogger) Trace(_ context.Context, _ time.Time, fc func() (string, int64), _ error) {
	sql, _ := fc()
	if strings.HasPrefix(strings.TrimSpace(strings.ToUpper(sql)), "SELECT") {
		l.count.Add(1)
	}
}

func TestPostResultsFullInboxLargeBatchHasBoundedSelects(t *testing.T) {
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
	fillers := make([]model.FetchInbox, inboxPendingLimit)
	fillAt := time.Now()
	for i := range fillers {
		fillers[i] = model.FetchInbox{
			ID: uuid.New(), CreatedAt: fillAt, SourceID: &srcID,
			Payload: []byte(`{"success":false}`), QueuePosition: int64(i + 1), NextAttemptAt: fillAt,
		}
	}
	if err := db.CreateInBatches(&fillers, 1000).Error; err != nil {
		t.Fatal(err)
	}
	var selects atomic.Int64
	cdb := db.Session(&gorm.Session{Logger: selectCountLogger{Interface: logger.Discard, count: &selects}})
	h := NewHandler(nil, nil, nil, nil, cdb)
	r := gin.New()
	r.POST("/results", h.PostResults)

	bigBody := make([]byte, 0, 1024*1024)
	bigBody = append(bigBody, `{"results":[`...)
	for i := 0; i < maxFetchResults; i++ {
		if i > 0 {
			bigBody = append(bigBody, ',')
		}
		bigBody = append(bigBody, fmt.Sprintf(`{"source_id":"%s","success":false,"content_hash":"c-%d"}`, srcID.String(), i)...)
	}
	bigBody = append(bigBody, `]}`...)

	selects.Store(0)
	w := postFetchResults(t, r, string(bigBody))
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"deferred":20000`) {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if got := selects.Load(); got > 2 {
		t.Fatalf("full-inbox 20000-row rejection issued %d SELECTs, want <= 2", got)
	}

	// Drain the pending fillers, then a normal new batch must also use chunked
	// SELECTs and keep dedupe behavior unchanged.
	if err := db.Model(&model.FetchInbox{}).Where("processed_at IS NULL").Update("processed_at", time.Now()).Error; err != nil {
		t.Fatal(err)
	}
	const normalCount = 2500
	normalBody := make([]byte, 0, 256*1024)
	normalBody = append(normalBody, `{"results":[`...)
	for i := 0; i < normalCount; i++ {
		if i > 0 {
			normalBody = append(normalBody, ',')
		}
		normalBody = append(normalBody, fmt.Sprintf(`{"source_id":"%s","success":false,"content_hash":"new-%d"}`, srcID.String(), i)...)
	}
	normalBody = append(normalBody, `]}`...)

	selects.Store(0)
	w = postFetchResults(t, r, string(normalBody))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"processed":2500`) {
		t.Fatalf("normal batch status=%d body=%s", w.Code, w.Body.String())
	}
	if got := selects.Load(); got > 10 {
		t.Fatalf("2500-row new batch issued %d SELECTs, want <= 10", got)
	}

	selects.Store(0)
	w = postFetchResults(t, r, string(normalBody))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"processed":0`) {
		t.Fatalf("duplicate retry status=%d body=%s", w.Code, w.Body.String())
	}
	if got := selects.Load(); got > 10 {
		t.Fatalf("duplicate retry issued %d SELECTs, want <= 10", got)
	}
}

func setShortInboxLease(t *testing.T, lease, interval time.Duration) {
	t.Helper()
	origLease, origInterval := inboxLeaseDuration, inboxRenewInterval
	inboxLeaseDuration, inboxRenewInterval = lease, interval
	t.Cleanup(func() {
		inboxLeaseDuration, inboxRenewInterval = origLease, origInterval
	})
}

// Heartbeat notices a mid-flight takeover (renewInboxClaim renewed=false),
// cancels processOne's child context and never writes over the new owner.
func TestInboxHeartbeatCancelsWorkOnTakeover(t *testing.T) {
	setShortInboxLease(t, 200*time.Millisecond, 20*time.Millisecond)
	db, _ := openInboxSQLitePair(t)
	rebuild := &inboxTestRebuildTrigger{}
	rowID := uuid.New()
	now := time.Now()
	if err := db.Create(&model.FetchInbox{
		ID: rowID, CreatedAt: now, Payload: []byte(`{"success":false}`),
		NextAttemptAt: now, QueuePosition: 1,
	}).Error; err != nil {
		t.Fatal(err)
	}

	started := make(chan struct{})
	workCtxErr := make(chan error, 1)
	h := NewHandler(nil, nil, rebuild, nil, db)
	h.processOneFn = func(ctx context.Context, _ uuid.UUID, _ api.FetchResult) error {
		close(started)
		select {
		case <-ctx.Done():
			workCtxErr <- ctx.Err()
			return ctx.Err()
		case <-time.After(5 * time.Second):
			workCtxErr <- errors.New("work context was not canceled after takeover")
			return errors.New("work context was not canceled after takeover")
		}
	}

	type result struct {
		more bool
		err  error
	}
	resCh := make(chan result, 1)
	go func() {
		more, err := h.processInboxNext(context.Background())
		resCh <- result{more: more, err: err}
	}()

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("processOne was not entered")
	}
	otherOwner := uuid.NewString()
	if err := db.Model(&model.FetchInbox{}).Where("id = ?", rowID).
		Updates(map[string]any{
			"processing_owner": otherOwner,
			"processing_until": time.Now().Add(time.Minute),
		}).Error; err != nil {
		t.Fatal(err)
	}

	select {
	case res := <-resCh:
		if !res.more || res.err != nil {
			t.Fatalf("processInboxNext after takeover more=%v err=%v, want more=true err=nil", res.more, res.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("processInboxNext did not return after lease loss")
	}
	select {
	case err := <-workCtxErr:
		if err == nil {
			t.Fatal("processOne saw nil ctx.Err after takeover")
		}
	case <-time.After(time.Second):
		t.Fatal("processOne did not observe child context cancellation")
	}

	var row model.FetchInbox
	if err := db.First(&row, "id = ?", rowID).Error; err != nil {
		t.Fatal(err)
	}
	if row.ProcessedAt != nil {
		t.Fatal("stale worker marked row processed after takeover")
	}
	if row.ProcessingOwner != otherOwner || row.ProcessingUntil == nil {
		t.Fatalf("takeover owner lease overwritten: %+v", row)
	}
	if row.Attempts != 0 {
		t.Fatalf("stale worker bumped attempts to %d", row.Attempts)
	}
	if rebuild.calls != 0 {
		t.Fatalf("stale worker triggered %d rebuilds", rebuild.calls)
	}
}

// Heartbeat extends a short lease past its original deadline and joins cleanly
// so the normal completion CAS succeeds with no goroutine leak.
func TestInboxHeartbeatRenewsLeaseAndCompletesCleanly(t *testing.T) {
	const lease = 2 * time.Second
	setShortInboxLease(t, lease, 30*time.Millisecond)
	db, _ := openInboxSQLitePair(t)
	rebuild := &inboxTestRebuildTrigger{}
	rowID := uuid.New()
	now := time.Now()
	if err := db.Create(&model.FetchInbox{
		ID: rowID, CreatedAt: now, Payload: []byte(`{"success":false}`),
		NextAttemptAt: now, QueuePosition: 1,
	}).Error; err != nil {
		t.Fatal(err)
	}

	var renewed bool
	var workDone <-chan struct{}
	h := NewHandler(nil, nil, rebuild, nil, db)
	h.processOneFn = func(ctx context.Context, id uuid.UUID, _ api.FetchResult) error {
		workDone = ctx.Done()
		// The initial lease cannot extend past this point. Wait for a real
		// renewal, with a deadline even if the heartbeat stops entirely.
		initialLimit := time.Now().Add(lease)
		tick := time.NewTicker(15 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-tick.C:
				var row model.FetchInbox
				if err := h.db.WithContext(ctx).First(&row, "id = ?", id).Error; err != nil {
					return err
				}
				if row.ProcessingUntil != nil && row.ProcessingUntil.After(initialLimit) && row.ProcessingUntil.After(time.Now()) {
					renewed = true
					return nil
				}
			}
		}
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	more, err := h.processInboxNext(ctx)
	if !more || err != nil {
		t.Fatalf("processInboxNext more=%v err=%v", more, err)
	}
	if !renewed {
		t.Fatal("work returned without a heartbeat renewal")
	}
	var row model.FetchInbox
	if err := db.First(&row, "id = ?", rowID).Error; err != nil {
		t.Fatal(err)
	}
	if row.ProcessedAt == nil || row.ProcessingOwner != "" || row.ProcessingUntil != nil {
		t.Fatalf("completed row state wrong: %+v", row)
	}
	if rebuild.calls != 1 {
		t.Fatalf("rebuild calls = %d, want 1", rebuild.calls)
	}

	select {
	case <-workDone:
	default:
		t.Fatal("worker context still active after heartbeat completion")
	}
}

// Even if processOne returns nil after its lease expired without takeover, the
// completion CAS requires an unexpired processing_until and updates 0 rows.
func TestInboxCompletionCASRefusesExpiredLease(t *testing.T) {
	db := r10FetcherDB(t)
	rebuild := &inboxTestRebuildTrigger{}
	rowID := uuid.New()
	now := time.Now()
	if err := db.Create(&model.FetchInbox{
		ID: rowID, CreatedAt: now, Payload: []byte(`{"success":false}`),
		NextAttemptAt: now, QueuePosition: 1,
	}).Error; err != nil {
		t.Fatal(err)
	}
	h := NewHandler(nil, nil, rebuild, nil, db)
	h.processOneFn = func(_ context.Context, id uuid.UUID, _ api.FetchResult) error {
		past := time.Now().Add(-time.Second)
		return db.Model(&model.FetchInbox{}).Where("id = ?", id).
			Update("processing_until", &past).Error
	}

	more, err := h.processInboxNext(context.Background())
	if !more || err != nil {
		t.Fatalf("processInboxNext more=%v err=%v, want quiet no-op", more, err)
	}
	var row model.FetchInbox
	if err := db.First(&row, "id = ?", rowID).Error; err != nil {
		t.Fatal(err)
	}
	if row.ProcessedAt != nil {
		t.Fatal("expired-lease completion CAS updated row")
	}
	if rebuild.calls != 0 {
		t.Fatalf("expired-lease completion triggered %d rebuilds", rebuild.calls)
	}
}

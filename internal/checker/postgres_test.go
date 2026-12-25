package checker

import (
	"context"
	"fmt"
	"github.com/Eiyuuzaki/paily-on-nas/internal/checkqueue"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/pgtest"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPostgresDelivery(t *testing.T) {
	db := pgtest.Open(t)
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	id := uuid.New()
	node := model.Node{ID: id, Hash: id.String(), Raw: `{"server":"example.invalid"}`, Server: "example.invalid", Protocol: "http", CreatedAt: time.Now().Add(-72 * time.Hour)}
	must(db.Create(&node).Error)
	vote := func(age time.Duration, latency int) {
		row := model.NodeInitialCheck{NodeID: id, CheckRunID: uuid.New(), CheckedAt: time.Now().Add(-age), LatencyMs: latency, CheckerTag: "default"}
		must(db.Create(&row).Error)
	}
	due := func() bool {
		var rows []model.Node
		// Parameter order mirrors GetNodes: repMinGroup, repPerServer,
		// repPerServer, repMinGroup, exploreSlots, unverified on,
		// unverified pct, gradeSMin, proofRounds, probation cutoff, retestSnapshot, UTC day.
		cutoff := time.Now().Add(-24 * time.Hour)
		must(db.Raw(probeSetQuery("postgres"), 3, 2, 2, 3, 6, true, 70, 0.85, 4, cutoff, "", time.Now().UTC().Format("2006-01-02")).Scan(&rows).Error)
		for _, n := range rows {
			if n.ID == id {
				return true
			}
		}
		return false
	}
	if !due() {
		t.Fatal("never measured node missed")
	}
	vote(25*time.Hour, -1)
	if !due() {
		t.Fatal("expired node missed its next opportunity")
	}
	vote(6*time.Hour, -1)
	if due() {
		t.Fatal("long-dead node prematurely rescheduled")
	}
	vote(5*time.Hour, 22)
	vote(time.Hour/2, -1)
	h := NewHandler(db, nil, nil, NoopScoring{}, NoopCacheRebuild{}, nil)
	decide := func(sparse int) bool {
		_, err := h.batchAliveDecision(ctx, []uuid.UUID{id}, uuid.New(), 240, sparse)
		must(err)
		var n model.Node
		must(db.First(&n, "id = ?", id).Error)
		return n.Alive
	}
	if !decide(24) || decide(0) || decide(3) {
		t.Fatal("sparse window should borrow at most one vote within its horizon")
	}
	vote(time.Minute, -1)
	if decide(24) {
		t.Fatal("two recent failures should win")
	}
	must(db.Create(&model.Config{Key: checkqueue.Key, Value: id.String() + "," + id.String()}).Error)
	must(checkqueue.ImportPending(db))
	must(checkqueue.ImportPending(db))
	n, err := checkqueue.Count(db)
	must(err)
	if n != 1 {
		t.Fatal("legacy queue migration lost or duplicated work")
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	type claim struct {
		run   uuid.UUID
		nodes []model.Node
		err   error
	}
	claims := make(chan claim, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			run := uuid.New()
			<-start
			rows, e := checkqueue.Claim(db, "default", run, time.Hour)
			claims <- claim{run, rows, e}
		}()
	}
	close(start)
	wg.Wait()
	close(claims)
	var owner uuid.UUID
	for c := range claims {
		must(c.err)
		if len(c.nodes) > 0 {
			if owner != uuid.Nil {
				t.Fatal("queue delivered twice")
			}
			owner = c.run
		}
	}
	if owner == uuid.Nil {
		t.Fatal("no consumer received work")
	}
	held, err := checkqueue.Claim(db, "default", owner, time.Hour)
	must(err)
	if len(held) != 1 || held[0].ID != id {
		t.Fatal("lost claim response did not replay")
	}
	must(db.Exec("UPDATE urgent_checks SET lease_until = now() - interval '1 second'").Error)
	run := uuid.New()
	rows, err := checkqueue.Claim(db, "default", run, time.Hour)
	must(err)
	if len(rows) != 1 {
		t.Fatal("lease did not expire")
	}
	// ServeHTTP flushes Gin's deferred status for bodyless 204/409 replies.
	router := gin.New()
	router.POST("/results", h.PostResults)
	submit := func(rid uuid.UUID) int {
		w := httptest.NewRecorder()
		body := fmt.Sprintf(`{"results":[{"node_id":"%s","initial":{"latency_ms":38},"deep":{"avg_latency_ms":41,"jitter_ms":3,"region":"ZZ","region_source":"native_egress"}}]}`, id)
		req := httptest.NewRequest(http.MethodPost, "/results", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Check-Run-Id", rid.String())
		req.Header.Set("X-Check-Urgent", "1")
		router.ServeHTTP(w, req)
		return w.Code
	}
	if got := submit(owner); got != 409 {
		t.Fatalf("replaced owner: %d", got)
	}
	// Fail after the ACK within the transaction, then retry the same run id.
	must(db.Exec(`ALTER TABLE check_works ADD CONSTRAINT reject_work CHECK (false)`).Error)
	if got := submit(run); got != 500 {
		t.Fatalf("commit failure: %d", got)
	}
	var count int64
	must(db.Model(&model.CheckerRun{}).Count(&count).Error)
	if count != 0 {
		t.Fatal("rolled back verdict persisted")
	}
	must(db.Model(&model.UrgentCheck{}).Where("run_id=?", run).Count(&count).Error)
	if count != 1 {
		t.Fatal("failed transaction consumed claim")
	}
	must(db.Exec(`ALTER TABLE check_works DROP CONSTRAINT reject_work`).Error)
	if got := submit(run); got != 204 {
		t.Fatalf("resubmission: %d", got)
	}
	if got := submit(run); got != 200 {
		t.Fatalf("lost commit response: %d", got)
	}
	must(db.Model(&model.NodeDeepCheck{}).Where("check_run_id = ?", run).Count(&count).Error)
	if count != 1 {
		t.Fatal("duplicate observations")
	}
	must(db.Model(&model.UrgentCheck{}).Count(&count).Error)
	if count != 0 {
		t.Fatal("successful transaction did not consume work")
	}
	// One durable checkpoint should survive a later failure, even across handlers.
	must(db.Exec(`ALTER TABLE check_works ADD CONSTRAINT unfinished_only CHECK (finished_at IS NULL)`).Error)
	vote(0, 25)
	_, err = h.processNext(ctx)
	if err == nil {
		t.Fatal("simulated interruption did not fail")
	}
	var work model.CheckWork
	must(db.First(&work, "run_id = ?", run).Error)
	if !work.BreakerDone || work.FinishedAt != nil || len(work.Payload) == 0 {
		t.Fatalf("bad recovery checkpoint: %v", err)
	}
	must(db.Exec(`ALTER TABLE check_works DROP CONSTRAINT unfinished_only`).Error)
	restored := NewHandler(db, nil, nil, NoopScoring{}, NoopCacheRebuild{}, nil)
	ok, err := restored.processNext(ctx)
	must(err)
	if !ok {
		t.Fatal("pending round not recovered")
	}
	ok, err = restored.processNext(ctx)
	must(err)
	if ok {
		t.Fatal("completed work replayed")
	}
	var done model.CheckWork
	must(db.First(&done, "run_id = ?", run).Error)
	if done.FinishedAt == nil || len(done.Payload) != 0 {
		t.Fatal("incomplete finalization")
	}
	var updated model.Node
	must(db.First(&updated, "id = ?", id).Error)
	if !updated.Alive || updated.LastDirectCheckAt == nil || updated.Region != "ZZ" {
		t.Fatal("derived state was not restored")
	}
}

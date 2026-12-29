package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func openR12SQLite(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	return db
}

func execR12(t *testing.T, db *gorm.DB, query string, args ...any) {
	t.Helper()
	if err := db.Exec(query, args...).Error; err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
}

// R12/A-2: PipelineHealth must answer on SQLite with non-empty tables.
// The time aggregates come back as driver strings there; scanning them
// into *time.Time used to 500 whenever any source table had a row.
func TestPipelineHealthSQLiteNonEmpty(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := openR12SQLite(t)
	for _, ddl := range []string{
		`CREATE TABLE source_fetch_histories (fetched_at datetime, success boolean)`,
		`CREATE TABLE checker_runs (completed_at datetime)`,
		`CREATE TABLE check_works (finished_at datetime, created_at datetime)`,
		`CREATE TABLE urgent_checks (lease_until datetime, run_id text, created_at datetime, node_id text)`,
		`CREATE TABLE nodes (id text primary key, archived_at datetime, cf_account_id text)`,
		`CREATE TABLE configs (key text primary key, value text)`,
	} {
		execR12(t, db, ddl)
	}
	now := time.Now().UTC().Truncate(time.Second)
	fetched := now.Add(-time.Hour)
	completed := now.Add(-50 * time.Minute)
	finished := now.Add(-40 * time.Minute)
	oldestWork := now.Add(-30 * time.Minute)
	oldestUrgent := now.Add(-20 * time.Minute)
	// Mix storage shapes: driver-bound time.Time, RFC3339 text, and a
	// zone-less UTC stamp.
	execR12(t, db, `INSERT INTO source_fetch_histories VALUES (?, true)`, fetched)
	execR12(t, db, `INSERT INTO checker_runs VALUES (?)`, completed.Format(time.RFC3339Nano))
	execR12(t, db, `INSERT INTO check_works VALUES (?, ?)`, finished, finished.Add(-time.Minute))
	execR12(t, db, `INSERT INTO check_works VALUES (NULL, ?)`, oldestWork)
	execR12(t, db, `INSERT INTO urgent_checks VALUES (?, ?, ?, 'leased')`,
		now.Add(time.Hour), uuid.New().String(), oldestUrgent.Format("2006-01-02 15:04:05"))
	execR12(t, db, `INSERT INTO nodes VALUES ('leased',NULL,NULL),('retired',?,NULL),('limited',NULL,'account')`, now)
	execR12(t, db, `INSERT INTO configs VALUES ('cf_exhausted_ids','account'),('cf_exhausted_day',?)`, now.Format("2006-01-02"))
	execR12(t, db, `INSERT INTO urgent_checks VALUES (NULL,NULL,?,'retired'),(NULL,NULL,?,'missing'),(NULL,NULL,?,'limited')`, now, now, now)

	s := &Server{stats: &StatsHandler{db: db}, aliveCache: &cache.AliveCache{}}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/pipeline/health", nil)
	s.PipelineHealth(c)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	var resp struct {
		Activity struct {
			LastFetch     *time.Time `json:"last_fetch_success"`
			LastCheck     *time.Time `json:"last_check_commit"`
			LastProcessed *time.Time `json:"last_processed"`
			Unfinished    int64      `json:"unfinished_rounds"`
			OldestWork    *time.Time `json:"oldest_unfinished"`
			UrgentReady   int64      `json:"urgent_ready"`
			UrgentLeased  int64      `json:"urgent_leased"`
			OldestUrgent  *time.Time `json:"oldest_urgent"`
		} `json:"activity"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	a := resp.Activity
	for name, pair := range map[string][2]*time.Time{
		"last_fetch_success": {a.LastFetch, &fetched},
		"last_check_commit":  {a.LastCheck, &completed},
		"last_processed":     {a.LastProcessed, &finished},
		"oldest_unfinished":  {a.OldestWork, &oldestWork},
		"oldest_urgent":      {a.OldestUrgent, &oldestUrgent},
	} {
		if pair[0] == nil {
			t.Errorf("%s is null, want %v", name, pair[1])
		} else if !pair[0].Equal(*pair[1]) {
			t.Errorf("%s = %v, want %v", name, pair[0], pair[1])
		}
	}
	if a.Unfinished != 1 || a.UrgentLeased != 1 || a.UrgentReady != 0 {
		t.Errorf("counts unfinished=%d leased=%d ready=%d, want 1/1/0",
			a.Unfinished, a.UrgentLeased, a.UrgentReady)
	}
}

// R12 cross-review: only SQL NULL means "no rows yet". A present but
// empty/blank aggregate stamp is corrupt data and must error, not be
// silently reported as a healthy null.
func TestParsePipelineTimeEmptyStringIsError(t *testing.T) {
	if ts, err := parsePipelineTime(nil); ts != nil || err != nil {
		t.Fatalf("nil = (%v, %v), want (nil, nil)", ts, err)
	}
	for _, raw := range []string{"", "   ", "\t\n"} {
		s := raw
		if ts, err := parsePipelineTime(&s); err == nil {
			t.Errorf("parsePipelineTime(%q) = (%v, nil), want error", raw, ts)
		}
	}
}

// R12/A-3: node search results carry region_source like list/detail do.
func TestNodeSearchIncludesRegionSource(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := openR12SQLite(t)
	for _, ddl := range []string{
		`CREATE TABLE nodes (
			id text PRIMARY KEY, server text, protocol text, password text,
			hash text, region text, region_source text, alive boolean,
			score real, raw text, archived_at datetime)`,
		`CREATE TABLE node_initial_checks (id integer PRIMARY KEY, node_id text, checked_at datetime)`,
		`CREATE TABLE node_deep_checks (id integer PRIMARY KEY, node_id text, checked_at datetime)`,
		`CREATE TABLE node_sources (node_id text, source_id text)`,
	} {
		execR12(t, db, ddl)
	}
	execR12(t, db, `INSERT INTO nodes
		(id, server, protocol, password, hash, region, region_source, alive, score, raw)
		VALUES (?, 'node.example.com', 'vless', 'pw', 'hash-1', 'HK', 'native_egress', true, 0.9, '{}')`,
		uuid.New().String())

	h := &SearchHandler{db: db}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/nodes/search",
		bytes.NewReader([]byte(`{}`)))
	c.Request.Header.Set("Content-Type", "application/json")
	h.NodeSearch(c)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	var resp struct {
		Data []struct {
			RegionSource *string `json:"region_source"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Data) != 1 || resp.Data[0].RegionSource == nil ||
		*resp.Data[0].RegionSource != "native_egress" {
		t.Fatalf("search data = %+v, want one node with region_source native_egress", resp.Data)
	}
}

// R12/A-7: malformed streaming_result yields an empty map, not the
// partially decoded prefix.
func TestDeepCheckToRecordMalformedStreamingIsEmpty(t *testing.T) {
	rec := deepCheckToRecord(&model.NodeDeepCheck{
		StreamingResult: `{"netflix":true,"broken":}`,
	})
	if len(rec.StreamingResult) != 0 {
		t.Fatalf("streaming_result = %v, want empty", rec.StreamingResult)
	}
}

type failingBodyReader struct{ sent bool }

func (r *failingBodyReader) Read(p []byte) (int, error) {
	if !r.sent {
		r.sent = true
		return copy(p, "ip=203.0.113.9\nloc=HK\n"), nil
	}
	return 0, errors.New("connection reset")
}
func (r *failingBodyReader) Close() error { return nil }

// R12/A-8: a self-check body that fails mid-read is not ok, and its
// partial contents are not reported as measured fields.
func TestApplySelfCheckResponseBodyError(t *testing.T) {
	res := applySelfCheckResponse(selfCheckResult{Name: "direct_cf"}, &http.Response{
		StatusCode: http.StatusOK,
		Body:       &failingBodyReader{},
	})
	if res.OK {
		t.Fatal("truncated 200 response reported ok")
	}
	if !strings.Contains(res.Detail, "connection reset") {
		t.Fatalf("detail = %q, want read error", res.Detail)
	}
	if res.IP != "" || res.Loc != "" {
		t.Fatalf("partial fields reported: %+v", res)
	}

	ok := applySelfCheckResponse(selfCheckResult{Name: "direct_cf"}, &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader("ip=203.0.113.9\nloc=HK\ncolo=HKG\n")),
	})
	if !ok.OK || ok.IP != "203.0.113.9" || ok.Loc != "HK" || ok.Colo != "HKG" {
		t.Fatalf("healthy trace = %+v", ok)
	}
}

// R12/A-9: every pre-cache-write recheck failure carries
// errUsageCacheWrite so the refresher skips publishing the stale cache.
func TestAccountUsageRecheckFailuresMarkCacheWrite(t *testing.T) {
	// mutate runs inside the httptest handler goroutine, where
	// t.Fatal/FailNow is illegal; it returns its error and the test
	// goroutine reports it via the channel below.
	cases := []struct {
		name        string
		mutate      func(db *gorm.DB, id uuid.UUID) error
		wantPayload bool
	}{
		{
			name: "binding changed",
			mutate: func(db *gorm.DB, id uuid.UUID) error {
				return db.Exec(`UPDATE cf_accounts SET account_tag = 'changed-tag' WHERE id = ?`, id.String()).Error
			},
			wantPayload: false,
		},
		{
			name: "token removed",
			mutate: func(db *gorm.DB, id uuid.UUID) error {
				return os.Remove(cfTokenPath(id))
			},
			wantPayload: true,
		},
		{
			name: "account removed",
			mutate: func(db *gorm.DB, id uuid.UUID) error {
				return db.Exec(`DELETE FROM cf_accounts WHERE id = ?`, id.String()).Error
			},
			wantPayload: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := openCFUsageTestDB(t)
			id := uuid.New()
			seedCFUsageAccount(t, db, id, "visible-tag")
			t.Setenv("CF_TOKEN_DIR", t.TempDir())
			if err := writeTokenFile(id, "example-token"); err != nil {
				t.Fatal(err)
			}
			mutateErr := make(chan error, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/client/v4/accounts":
					_, _ = w.Write([]byte(`{"result":[{"id":"visible-tag"}]}`))
				case "/client/v4/graphql":
					select {
					case mutateErr <- tc.mutate(db, id):
					default: // a repeat call must not block the handler
					}
					_, _ = w.Write([]byte(`{"data":{"viewer":{"accounts":[{"workersInvocationsAdaptive":[],"pagesFunctionsInvocationsAdaptiveGroups":[]}]}}}`))
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)
			oldBase := cfAPIBaseURL
			cfAPIBaseURL = server.URL
			t.Cleanup(func() { cfAPIBaseURL = oldBase })

			payload, err := NewCFHandler(db).accountUsage(t.Context(), id, true)
			select {
			case merr := <-mutateErr:
				if merr != nil {
					t.Fatalf("mutate: %v", merr)
				}
			default:
				t.Fatalf("mutate never ran (accountUsage err = %v)", err)
			}
			if !errors.Is(err, errUsageCacheWrite) {
				t.Fatalf("err = %v, want errUsageCacheWrite", err)
			}
			if tc.wantPayload && payload == nil {
				t.Fatal("fresh payload dropped on recheck failure")
			}
			if !tc.wantPayload && payload != nil {
				t.Fatalf("payload = %v, want nil on binding change", payload)
			}
		})
	}
}

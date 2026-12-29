package handler

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	api "github.com/Eiyuuzaki/paily-on-nas/internal/api/generated"
	"github.com/Eiyuuzaki/paily-on-nas/internal/paging"
	"github.com/Eiyuuzaki/paily-on-nas/internal/source"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func TestSearchBatches(t *testing.T) {
	db := openR12SQLite(t)
	h := &SearchHandler{db: db}
	post := func(body string, run gin.HandlerFunc, status int, dest any) {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("POST", "/", bytes.NewBufferString(body))
		c.Request.Header.Set("Content-Type", "application/json")
		run(c)
		if w.Code != status {
			t.Fatalf("status %d want %d", w.Code, status)
		}
		if dest != nil {
			if err := json.Unmarshal(w.Body.Bytes(), dest); err != nil {
				t.Fatal(err)
			}
		}
	}
	// No tables yet. Invalid expressions must fail before reading any rows.
	post(`{"expr":"("}`, h.NodeSearch, 400, nil)
	post(`{"expr":"("}`, h.SourceSearch, 400, nil)
	for _, ddl := range []string{
		`CREATE TABLE nodes(id text primary key, server text, protocol text, hash text, region text, region_source text, alive boolean, score real, archived_at datetime)`,
		`CREATE TABLE node_sources(node_id text, source_id text)`,
		`CREATE TABLE node_initial_checks(id integer primary key, node_id text, checked_at datetime, latency_ms integer)`,
		`CREATE TABLE node_deep_checks(id integer primary key, node_id text, checked_at datetime, streaming_result text, source text)`,
		`CREATE TABLE sources(id text primary key, identifier text, info text, status text, type text, origin text, content text, priority integer, content_changed_at datetime)`,
		`CREATE TABLE source_fetch_histories(id integer primary key, source_id text, success boolean, node_count integer, fetched_at datetime)`,
	} {
		execR12(t, db, ddl)
	}
	execR12(t, db, `WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<260)
 INSERT INTO nodes(id,region,alive) SELECT printf('00000000-0000-0000-0000-%012d',i),'HK',i%2=0 FROM seq`)
	// A simple preview must not read raw, password or related tables. The
	// fixture intentionally omits those columns. Fail if a second batch runs.
	batches := 0
	if err := db.Callback().Query().After("gorm:query").Register("test:preview_batches", func(tx *gorm.DB) {
		if tx.Statement.Table == "nodes" {
			batches++
		}
	}); err != nil {
		t.Fatal(err)
	}
	var preview api.FilterPreviewResponse
	post(`{"target":"node","expr":"true"}`, (&FilterHandler{db: db}).Preview, 200, &preview)
	if batches != 1 || preview.Nodes == nil || len(*preview.Nodes) != 100 || preview.Truncated == nil || !*preview.Truncated {
		t.Fatalf("preview did not stop in first batch: %d", batches)
	}
	var ordinary, filtered api.NodeListResponse
	post(`{"page":14,"limit":20}`, h.NodeSearch, 200, &ordinary)
	post(`{"page":14,"limit":20,"expr":"Region == 'HK'"}`, h.NodeSearch, 200, &filtered)
	if ordinary.Pagination.Total != 260 || filtered.Pagination.Total != 260 || len(ordinary.Data) != 0 || len(filtered.Data) != 0 {
		t.Fatal("out-of-range page")
	}
	post(`{"page":13,"limit":20}`, h.NodeSearch, 200, &ordinary)
	post(`{"page":13,"limit":20,"expr":"Region == 'HK'"}`, h.NodeSearch, 200, &filtered)
	if len(ordinary.Data) != 20 || len(filtered.Data) != 20 {
		t.Fatal("short page")
	}
	for i, n := range ordinary.Data {
		if n.Id != filtered.Data[i].Id {
			t.Fatal("unstable page order")
		}
	}
	src := uuid.New()
	execR12(t, db, `INSERT INTO sources VALUES (?, 'demo','','active','subscribe','free-list','example feed',2,NULL)`, src)
	execR12(t, db, `INSERT INTO node_sources SELECT id, ? FROM nodes`, src)
	execR12(t, db, `INSERT INTO source_fetch_histories VALUES (1,?,true,9,CURRENT_TIMESTAMP)`, src)
	execR12(t, db, `UPDATE nodes SET archived_at=CURRENT_TIMESTAMP WHERE id=?`, ordinary.Data[19].Id)
	var result api.SourceListResponse
	post(`{"expr":"Identifier == 'demo'"}`, h.SourceSearch, 200, &result)
	if len(result.Data) != 1 {
		t.Fatal("missing source")
	}
	for _, tc := range []struct {
		expr string
		want int
	}{
		{"Content == 'example feed' && Priority == 2 && Origin == 'free-list'", 1},
		{"Content == '' || Priority == 0", 0},
		{"$env['Con' + 'tent'] == 'example feed' && $env['Prior' + 'ity'] == 2", 1},
	} {
		var found api.SourceListResponse
		var sample api.FilterPreviewResponse
		post(`{"expr":"`+tc.expr+`"}`, h.SourceSearch, 200, &found)
		post(`{"target":"source","expr":"`+tc.expr+`"}`, (&FilterHandler{db: db}).Preview, 200, &sample)
		if len(found.Data) != tc.want || sample.Sources == nil || len(*sample.Sources) != tc.want {
			t.Fatalf("search or preview mismatch for %s, want %d", tc.expr, tc.want)
		}
	}
	row := result.Data[0]
	if row.AliveNodeCount == nil || *row.AliveNodeCount != 129 || row.CurrentNodeCount == nil || *row.CurrentNodeCount != 259 || row.LatestFetchNodeCount == nil || *row.LatestFetchNodeCount != 9 {
		t.Fatal("incorrect counts")
	}
	execR12(t, db, `INSERT INTO node_initial_checks VALUES(1,?,CURRENT_TIMESTAMP,23)`, ordinary.Data[18].Id)
	execR12(t, db, `INSERT INTO node_deep_checks(id,node_id,checked_at,streaming_result,source) VALUES(1,?,CURRENT_TIMESTAMP,'{"demo":true}','direct')`, ordinary.Data[18].Id)
	// Only a Sources expression needs the body. Inspect the SQL actually run.
	var sourceReads []string
	if err := db.Callback().Query().After("gorm:query").Register("test:source_columns", func(tx *gorm.DB) {
		if tx.Statement.Table == "sources" {
			sourceReads = append(sourceReads, tx.Statement.SQL.String())
		}
	}); err != nil {
		t.Fatal(err)
	}
	nodes, err := previewNodes(t.Context(), db, "SourcePriority == 2", 101)
	if err != nil || len(nodes) != 101 || len(sourceReads) != 1 || !strings.Contains(sourceReads[0], "id, priority") || strings.Contains(sourceReads[0], "content") {
		t.Fatalf("priority projection reads=%d matches=%d err=%v", len(sourceReads), len(nodes), err)
	}
	execR12(t, db, `UPDATE sources SET content='fixture'`)
	nodes, err = previewNodes(t.Context(), db, "Sources[0].Content == 'fixture'", 1)
	if err != nil || len(nodes) != 1 {
		t.Fatalf("source details missing: %v", err)
	}
	post(`{"expr":"SourcePriority == 2 && Latency == 23 && Streaming.demo"}`, h.NodeSearch, 200, &filtered)
	if len(filtered.Data) != 1 || filtered.Data[0].Id != ordinary.Data[18].Id {
		t.Fatal("missing related fields")
	}
}

func TestSourcePreviewBatches(t *testing.T) {
	db := openR12SQLite(t)
	execR12(t, db, `CREATE TABLE sources(id text primary key, identifier text, info text, status text, type text, origin text, content text)`)
	execR12(t, db, `WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<370)
 INSERT INTO sources(id,identifier,content) SELECT printf('00000000-0000-0000-0000-%012d',i),CASE WHEN i>256 THEN 'match' ELSE 'skip' END,'preview' FROM seq`)
	var queries []string
	if err := db.Callback().Query().After("gorm:query").Register("test:preview_sources", func(tx *gorm.DB) { queries = append(queries, tx.Statement.SQL.String()) }); err != nil {
		t.Fatal(err)
	}
	rows, err := previewSources(t.Context(), db, "Identifier == 'match'", 101)
	if err != nil || len(rows) != 101 || rows[0].Content != "preview" || len(queries) != 3 {
		t.Fatalf("rows=%d queries=%d err=%v", len(rows), len(queries), err)
	}
	for _, sql := range queries[:2] {
		if strings.Contains(sql, "content") || strings.Contains(sql, "SELECT *") || !strings.Contains(sql, "LIMIT") {
			t.Fatal("unbounded source projection")
		}
	}
	if !strings.Contains(queries[2], "id IN") {
		t.Fatal("missing result page restriction")
	}
}

func TestPageLimits(t *testing.T) {
	checkPageLimits(t, openIgnoreDeadTestDB(t))
}

func checkPageLimits(t *testing.T, db *gorm.DB) {
	t.Helper()
	search := &SearchHandler{db: db}
	list := &SourceHandler{svc: source.NewService(db, nil)}
	page, limit := paging.MaxPage+1, paging.MaxLimit+1
	for _, tc := range []struct {
		name string
		run  gin.HandlerFunc
		expr string
	}{
		{"list", func(c *gin.Context) { list.List(c, api.SourceListParams{Page: &page, Limit: &limit}) }, ""},
		{"nodes", search.NodeSearch, ""}, {"sources", search.SourceSearch, ""},
		{"filtered nodes", search.NodeSearch, "true"}, {"filtered sources", search.SourceSearch, "true"},
	} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		body, err := json.Marshal(gin.H{"page": page, "limit": limit, "expr": tc.expr})
		if err != nil {
			t.Fatal(err)
		}
		c.Request = httptest.NewRequest("POST", "/", bytes.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		tc.run(c)
		var got struct {
			Pagination api.PaginationInfo
			Data       []json.RawMessage
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil {
			t.Fatalf("%s unexpected response %d", tc.name, w.Code)
		}
		if got.Pagination.Page != paging.MaxPage || got.Pagination.Limit != paging.MaxLimit || len(got.Data) != 0 {
			t.Errorf("%s page=%d limit=%d rows=%d", tc.name, got.Pagination.Page, got.Pagination.Limit, len(got.Data))
		}
	}
}

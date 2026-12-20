package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/gin-gonic/gin"
)

// Verify 8-6: the patrol reports every orphan pair's count and the total,
// and a failed count query is a 500, never a partial report.
func TestConsistencyPatrolReportsOrphanCounts(t *testing.T) {
	steps := make([]dbtest.Step, 0, len(orphanPairs)+1)
	wantTotal := int64(0)
	for i, pair := range orphanPairs {
		n := int64(i + 1)
		wantTotal += n
		// Match on the child table name as it appears in the query text.
		table := pair.query[strings.Index(pair.query, "FROM ")+5:]
		table = table[:strings.Index(table, " c ")]
		steps = append(steps, dbtest.Step{SQL: table, Columns: "count", Rows: []dbtest.Row{{n}}})
	}
	const wantDuplicateSourceGroups int64 = 3
	steps = append(steps, dbtest.Step{
		SQL:     "GROUP BY type, content_hash",
		Columns: "count",
		Rows:    []dbtest.Row{{wantDuplicateSourceGroups}},
	})
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/consistency", nil)
	NewConsistencyHandler(dbtest.Open(t, steps...)).Get(c)
	if w.Code != http.StatusOK {
		t.Fatalf("patrol: %d %s", w.Code, w.Body.String())
	}
	var body struct {
		Orphans               map[string]int64 `json:"orphans"`
		Total                 int64            `json:"total"`
		DuplicateSourceGroups *int64           `json:"duplicate_source_groups"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Total != wantTotal || len(body.Orphans) != len(orphanPairs) {
		t.Fatalf("total=%d pairs=%d, want %d/%d", body.Total, len(body.Orphans), wantTotal, len(orphanPairs))
	}
	if body.DuplicateSourceGroups == nil {
		t.Fatal("response missing duplicate_source_groups")
	}
	if *body.DuplicateSourceGroups != wantDuplicateSourceGroups {
		t.Fatalf("duplicate_source_groups=%d, want %d", *body.DuplicateSourceGroups, wantDuplicateSourceGroups)
	}
	for i, pair := range orphanPairs {
		if body.Orphans[pair.name] != int64(i+1) {
			t.Fatalf("%s = %d, want %d", pair.name, body.Orphans[pair.name], i+1)
		}
	}
}

func TestConsistencyPatrolFailsClosedOnQueryError(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/consistency", nil)
	NewConsistencyHandler(dbtest.Open(t, dbtest.Step{SQL: "node_sources", Err: dbtest.ErrRead})).Get(c)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("patrol failure: %d %s", w.Code, w.Body.String())
	}
}

func TestConsistencyPatrolFailsClosedOnDuplicateSourceQueryError(t *testing.T) {
	steps := make([]dbtest.Step, 0, len(orphanPairs)+1)
	for _, pair := range orphanPairs {
		table := pair.query[strings.Index(pair.query, "FROM ")+5:]
		table = table[:strings.Index(table, " c ")]
		steps = append(steps, dbtest.Step{
			SQL:     table,
			Columns: "count",
			Rows:    []dbtest.Row{{int64(0)}},
		})
	}
	steps = append(steps, dbtest.Step{
		SQL: "GROUP BY type, content_hash",
		Err: dbtest.ErrRead,
	})

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/consistency", nil)
	NewConsistencyHandler(dbtest.Open(t, steps...)).Get(c)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("duplicate source query failure: %d %s", w.Code, w.Body.String())
	}
}

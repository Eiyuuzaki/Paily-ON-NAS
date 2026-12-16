package handler

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	_ "github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/format/clash"
	"github.com/gin-gonic/gin"
)

func TestTemplateEditorDoesNotMaskFailedReads(t *testing.T) {
	for _, tc := range []struct {
		name   string
		step   dbtest.Step
		status int
	}{
		{"lookup failed", dbtest.Step{SQL: "format_configs", Err: dbtest.ErrRead}, 500},
		{"invalid saved object", dbtest.Step{SQL: "format_configs", Columns: "config", Rows: []dbtest.Row{{"null"}}}, 500},
		{"no custom template", dbtest.Step{SQL: "format_configs", Columns: "config"}, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("GET", "/format-configs/clash", nil)
			(&FormatConfigHandler{db: dbtest.Open(t, tc.step)}).Get(c, "clash")
			if w.Code != tc.status || strings.Contains(w.Body.String(), `"template"`) != (tc.status == 200) {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
		})
	}
}

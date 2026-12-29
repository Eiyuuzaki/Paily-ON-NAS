package handler

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/pgtest"
	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/format"
	_ "github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/format/clash"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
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

func TestFormatConfigConditionalCreate(t *testing.T) {
	factory, ok := format.Get("clash")
	if !ok {
		t.Fatal("clash factory not registered")
	}
	defaults := factory.DefaultConfig()
	for _, tc := range []struct {
		name   string
		lost   bool
		end    string
		status int
	}{
		{"first writer", false, "COMMIT", 200},
		{"another writer created the row", true, "ROLLBACK", 409},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := dbtest.Open(t,
				dbtest.Step{SQL: "BEGIN", Write: true},
				dbtest.Step{SQL: "FOR UPDATE", Columns: "config"},
				dbtest.Step{SQL: "INSERT INTO", Write: true, NoMatch: tc.lost, Check: func(sql string) {
					if !strings.Contains(sql, "ON CONFLICT DO NOTHING") {
						t.Error("an empty lookup must never overwrite a competing insert")
					}
				}},
				dbtest.Step{SQL: tc.end, Write: true},
			)
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("PUT", "/format-configs/clash",
				strings.NewReader(`{"config":`+string(defaults)+`}`))
			c.Request.Header.Set("If-Match", formatConfigETagValue(defaults))
			(&FormatConfigHandler{db: db}).Update(c, "clash")
			if w.Code != tc.status {
				t.Fatalf("status=%d, want %d", w.Code, tc.status)
			}
			if (w.Header().Get("ETag") != "") != (tc.status == 200) {
				t.Error("only a successful save should return a new ETag")
			}
		})
	}
}

func TestFormatConfigVersions(t *testing.T) {
	t.Run("SQLite", func(t *testing.T) {
		db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Discard})
		if err != nil {
			t.Fatal(err)
		}
		pool, err := db.DB()
		if err != nil {
			t.Fatal(err)
		}
		pool.SetMaxOpenConns(1)
		t.Cleanup(func() { pool.Close() })
		if err := db.AutoMigrate(&model.FormatConfig{}); err != nil {
			t.Fatal(err)
		}
		checkFormatConfigVersions(t, db)
	})
	t.Run("PostgreSQL", func(t *testing.T) {
		checkFormatConfigVersions(t, pgtest.Open(t))
	})
}

func checkFormatConfigVersions(t *testing.T, db *gorm.DB) {
	t.Helper()
	h := &FormatConfigHandler{db: db}
	request := func(method, etag, body string, want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(method, "/format-configs/clash", strings.NewReader(body))
		if method == "GET" {
			h.Get(c, "clash")
		} else {
			c.Request.Header.Set("If-Match", etag)
			h.Update(c, "clash")
		}
		if w.Code != want {
			t.Fatalf("%s status=%d, want %d", method, w.Code, want)
		}
		return w.Header().Get("ETag")
	}
	const first = `{"config":{"template":"proxy-groups: [{name: first, type: select, proxies: [DIRECT]}]"}}`
	const second = `{"config":{"template":"proxy-groups: [{name: second, type: select, proxies: [DIRECT]}]"}}`
	initial := request("GET", "", "", 200)
	saved := request("PUT", initial, first, 200)
	if initial == "" || saved == "" || saved == initial {
		t.Fatal("first save must advance the default version")
	}
	request("PUT", initial, second, 409)
	if request("GET", "", "", 200) != saved {
		t.Fatal("stale write changed the saved config")
	}
	updated := request("PUT", saved, second, 200)
	if updated == saved || updated == "" || request("GET", "", "", 200) != updated {
		t.Fatal("the latest version should allow another edit")
	}
}

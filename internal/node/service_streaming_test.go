package node

import (
	"reflect"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestStreamingFilterConditionValidServices(t *testing.T) {
	services := []string{"Netflix", "hulu", "Disney+", "HBO_Max", "netflix"}
	wantArgs := []any{"netflix", "hulu", "disney+", "hbo_max"}

	tests := []struct {
		name      string
		dialect   string
		predicate string
	}{
		{
			name:      "postgres",
			dialect:   "postgres",
			predicate: `(paily_safe_jsonb(streaming_result) ->> ?) IN ('true', '1')`,
		},
		{
			name:      "sqlite",
			dialect:   "sqlite",
			predicate: `(CASE WHEN json_valid(streaming_result) THEN json_extract(streaming_result, '$."' || ? || '"') END) IN (1, 'true', '1')`,
		},
		{
			name:      "default",
			dialect:   "",
			predicate: `(CASE WHEN json_valid(streaming_result) THEN json_extract(streaming_result, '$."' || ? || '"') END) IN (1, 'true', '1')`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			condition, args, ok := streamingFilterCondition(tt.dialect, services)
			if !ok {
				t.Fatal("streamingFilterCondition returned false for valid services")
			}

			wantCondition := strings.Join([]string{
				tt.predicate,
				tt.predicate,
				tt.predicate,
				tt.predicate,
			}, " AND ")
			if condition != wantCondition {
				t.Errorf("condition mismatch:\n got: %q\nwant: %q", condition, wantCondition)
			}
			if !reflect.DeepEqual(args, wantArgs) {
				t.Errorf("args mismatch: got %#v, want %#v", args, wantArgs)
			}
		})
	}
}

func TestStreamingFilterConditionInvalidServices(t *testing.T) {
	invalidServices := []string{
		"",
		"net flix",
		`net"flix`,
		"net'flix",
		"netflix\n",
		`net\flix`,
		"网飞",
		strings.Repeat("a", 65),
	}

	for _, dialect := range []string{"postgres", "sqlite"} {
		t.Run(dialect, func(t *testing.T) {
			for _, service := range invalidServices {
				t.Run("invalid="+service, func(t *testing.T) {
					// An invalid name must reject the entire filter, even
					// after valid predicates have already been accumulated.
					condition, args, ok := streamingFilterCondition(
						dialect,
						[]string{"Netflix", service, "access-chatgpt"},
					)
					if ok {
						t.Fatalf("invalid service %q unexpectedly accepted", service)
					}
					if condition != "" || args != nil {
						t.Fatalf(
							"rejected filter returned partial SQL: condition=%q args=%#v",
							condition, args,
						)
					}
				})
			}
		})
	}
}

func TestStreamingFilterConditionEmptyServices(t *testing.T) {
	for _, dialect := range []string{"postgres", "sqlite"} {
		t.Run(dialect, func(t *testing.T) {
			condition, args, ok := streamingFilterCondition(dialect, nil)
			if !ok || condition != "1 = 1" || args != nil {
				t.Fatalf(
					"empty filter = (%q, %#v, %v), want (%q, nil, true)",
					condition, args, ok, "1 = 1",
				)
			}
		})
	}
}

func TestStreamingFilterConditionSQLiteLegacyShapes(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file::memory:?cache=shared"), &gorm.Config{
		Logger: logger.Discard,
	})
	if err != nil {
		t.Fatalf("open sqlite database: %v", err)
	}

	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sql database: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	defer sqlDB.Close()

	if err := db.Exec(`CREATE TABLE t (streaming_result TEXT)`).Error; err != nil {
		t.Fatalf("create table: %v", err)
	}

	rows := []string{
		`{"netflix": true}`,
		`{"netflix": 1}`,
		`{"netflix": "true"}`,
		`{"netflix": "1"}`,
		`{"netflix": false}`,
		`{"netflix": "false"}`,
		`not-json`,
	}
	for _, row := range rows {
		if err := db.Exec(`INSERT INTO t (streaming_result) VALUES (?)`, row).Error; err != nil {
			t.Fatalf("insert row %q: %v", row, err)
		}
	}

	condition, args, ok := streamingFilterCondition("sqlite", []string{"netflix"})
	if !ok {
		t.Fatal("streamingFilterCondition returned false for netflix")
	}

	var count int64
	query := `SELECT count(*) FROM t WHERE ` + condition
	if err := db.Raw(query, args...).Scan(&count).Error; err != nil {
		t.Fatalf("query matching rows: %v", err)
	}
	if count != 4 {
		t.Errorf("matching row count = %d, want 4", count)
	}

	pgCondition, _, ok := streamingFilterCondition("postgres", []string{"netflix"})
	if !ok {
		t.Fatal("streamingFilterCondition returned false for postgres")
	}
	if pgCondition != `(paily_safe_jsonb(streaming_result) ->> ?) IN ('true', '1')` {
		t.Errorf("postgres condition = %q, want %q", pgCondition, `(paily_safe_jsonb(streaming_result) ->> ?) IN ('true', '1')`)
	}
}

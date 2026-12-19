package node

import (
	"reflect"
	"strings"
	"testing"
)

func TestStreamingFilterConditionValidServices(t *testing.T) {
	tests := []struct {
		name      string
		dialect   string
		predicate string
	}{
		{
			name:      "postgres",
			dialect:   "postgres",
			predicate: `(paily_safe_jsonb(streaming_result) ->> ?) = 'true'`,
		},
		{
			name:      "sqlite",
			dialect:   "sqlite",
			predicate: `(json_valid(streaming_result) AND json_extract(streaming_result, '$."' || ? || '"') = 1)`,
		},
		{
			name:      "default uses sqlite",
			dialect:   "",
			predicate: `(json_valid(streaming_result) AND json_extract(streaming_result, '$."' || ? || '"') = 1)`,
		},
	}

	services := []string{
		"NETFLIX",
		"netflix",
		"Access-ChatGPT",
		"ACCESS-CHATGPT",
		"Svc2",
	}
	wantArgs := []any{"netflix", "access-chatgpt", "svc2"}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			condition, args, ok := streamingFilterCondition(tt.dialect, services)
			if !ok {
				t.Fatal("valid services unexpectedly rejected")
			}

			wantCondition := strings.Join([]string{
				tt.predicate,
				tt.predicate,
				tt.predicate,
			}, " AND ")
			if condition != wantCondition {
				t.Fatalf("condition:\n got: %s\nwant: %s", condition, wantCondition)
			}
			if !reflect.DeepEqual(args, wantArgs) {
				t.Fatalf("args = %#v, want %#v", args, wantArgs)
			}
			if count := strings.Count(condition, "?"); count != len(wantArgs) {
				t.Fatalf("placeholder count = %d, want %d", count, len(wantArgs))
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
		"net.flix",
		"net_flix",
		"netflix\n",
		"网飞",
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

package settings

import (
	"context"
	"errors"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
)

func TestSettingsMissingMalformedAndZero(t *testing.T) {
	db := dbtest.Open(t, dbtest.Step{SQL: "configs", Columns: "key value", Rows: []dbtest.Row{
		{"bad", "invalid"}, {"disabled", " 0 "}, {"configured", " 17 "},
	}})
	v, err := Load(context.Background(), db, "missing", "bad", "disabled", "configured")
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]int{"missing": 9, "bad": 9, "disabled": 0, "configured": 17} {
		if got := v.Int(key, 9); got != want {
			t.Errorf("%s = %d, want %d", key, got, want)
		}
	}
}

func TestLimitsDoNotFallBackOnReadOrValidationFailure(t *testing.T) {
	ctx := context.Background()
	defaults := map[string]int{"days": 5}
	db := dbtest.Open(t,
		dbtest.Step{SQL: "configs", Err: dbtest.ErrRead},
		dbtest.Step{SQL: "configs", Columns: "key value", Rows: []dbtest.Row{{"days", "-1"}}},
		dbtest.Step{SQL: "configs", Columns: "key value", Rows: []dbtest.Row{{"days", "broken"}}},
		dbtest.Step{SQL: "configs", Columns: "key value", Rows: []dbtest.Row{{"days", "0"}}},
		dbtest.Step{SQL: "configs", Columns: "key value"},
	)
	if v, err := Limits(ctx, db, defaults); !errors.Is(err, dbtest.ErrRead) || v != nil {
		t.Fatalf("lookup failure returned %v, %v", v, err)
	}
	for range 2 {
		if v, err := Limits(ctx, db, defaults); err == nil || v != nil {
			t.Fatalf("invalid window returned %v, %v", v, err)
		}
	}
	for _, want := range []int{0, 5} {
		if v, err := Limits(ctx, db, defaults); err != nil || v["days"] != want {
			t.Fatalf("limits = %v, %v; want days=%d", v, err, want)
		}
	}
}

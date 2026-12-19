package sponsor

import (
	"context"
	"errors"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/filter"
	"github.com/google/uuid"
)

// Audit 10-2: a rule that matches with empty text is a match, not a miss.
func TestMatcherEmptyTextIsMatch(t *testing.T) {
	m := &Matcher{
		rules:       []model.Sponsor{{ID: uuid.New(), Text: "", FilterExpr: "true"}},
		defaultText: "example",
	}
	if got := m.Match(filter.NodeFilterEnv{}); got != "" {
		t.Fatalf("matched empty text: got %q", got)
	}
}

// B10#8: an uncompilable rule is identified once per snapshot and skipped.
func TestMatcherInvalidRuleIsRemembered(t *testing.T) {
	m := &Matcher{
		rules:       []model.Sponsor{{ID: uuid.New(), FilterExpr: "("}},
		defaultText: "example",
	}
	for range 2 {
		if got := m.Match(filter.NodeFilterEnv{}); got != "example" {
			t.Fatalf("invalid rule fallback: got %q", got)
		}
	}
	if !m.invalidRules[0] {
		t.Fatal("invalid rule was not remembered")
	}
}

// B10#8/S7: write-side validation fires before any database access.
func TestWriteValidationBeforeDatabase(t *testing.T) {
	svc := NewService(nil)
	for _, tc := range []struct{ name, expr string }{
		{"", "true"},
		{"example", ""},
		{"example", "("},
	} {
		if _, err := svc.Create(context.Background(), tc.name, "", tc.expr, 0); !errors.Is(err, ErrValidation) {
			t.Fatalf("Create(%q, %q): got %v, want ErrValidation", tc.name, tc.expr, err)
		}
	}
	expr := "("
	if _, err := svc.Update(context.Background(), uuid.New(), nil, nil, &expr, nil); !errors.Is(err, ErrValidation) {
		t.Fatalf("Update: got %v, want ErrValidation", err)
	}
	blank := "  "
	if _, err := svc.Update(context.Background(), uuid.New(), &blank, nil, nil, nil); !errors.Is(err, ErrValidation) {
		t.Fatalf("Update blank name: got %v, want ErrValidation", err)
	}
}

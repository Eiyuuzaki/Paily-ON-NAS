package sponsor

import (
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/filter"
	"github.com/google/uuid"
)

func sponsor(id string, text, expr string) model.Sponsor {
	return model.Sponsor{ID: uuid.MustParse(id), Text: text, FilterExpr: expr}
}

func TestMatcherPriorityAndDefault(t *testing.T) {
	env := filter.NodeFilterEnv{Server: "203.0.113.10", Protocol: "vless", Region: "HK", Score: 0.9}

	m := &Matcher{
		rules: []model.Sponsor{
			sponsor("11111111-1111-1111-1111-111111111111", "first", `Region == "HK"`),
			sponsor("22222222-2222-2222-2222-222222222222", "ignored-empty", ""),
			sponsor("33333333-3333-3333-3333-333333333333", "later-wins", `Score > 0.5`),
			sponsor("44444444-4444-4444-4444-444444444444", "no-match", `Region == "JP"`),
		},
		defaultText: "default-text",
	}
	if got := m.Match(env); got != "later-wins" {
		t.Fatalf("Match(high-score HK) = %q, want later-wins", got)
	}

	env.Region = "US"
	env.Score = 0.2
	if got := m.Match(env); got != "default-text" {
		t.Fatalf("Match(no matching rule) = %q, want default-text", got)
	}

	badExpr := &Matcher{
		rules: []model.Sponsor{
			sponsor("55555555-5555-5555-5555-555555555555", "bad", `Region ==`),
			sponsor("66666666-6666-6666-6666-666666666666", "fallback", `Protocol == "vless"`),
		},
		defaultText: "fallback-default",
	}
	if got := badExpr.Match(env); got != "fallback" {
		t.Fatalf("Match(invalid expression then valid rule) = %q, want fallback", got)
	}
}

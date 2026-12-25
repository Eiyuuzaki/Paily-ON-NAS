package checker

import (
	"strings"
	"testing"
)

func TestProbeSetQueryForcesSGradeEveryRound(t *testing.T) {
	query := strings.Join(strings.Fields(probeSetQuery("postgres")), " ")
	want := "SELECT id FROM nodes WHERE archived_at IS NULL AND alive = true AND score >= ?"
	if !strings.Contains(query, want) {
		t.Fatalf("probeSetQuery must force S-grade alive nodes into every round: %q", want)
	}
	if got := strings.Count(query, "AND score >= ?"); got != 1 {
		t.Fatalf("S-grade force branch must appear exactly once, got %d", got)
	}
}

func TestProbeSetQueryUsesSafeMetadataJSON(t *testing.T) {
	const verdictPredicate = "jsonb_typeof(paily_safe_jsonb(d.metadata)->'path_ok') = 'boolean'"
	pgQuery := probeSetQuery("postgres")
	if !strings.Contains(pgQuery, verdictPredicate) {
		t.Error("probeSetQuery must check verdict types through paily_safe_jsonb")
	}
	if strings.Contains(pgQuery, "metadata::jsonb") {
		t.Error("probeSetQuery must not cast metadata directly to jsonb")
	}

	// Placeholder count must match the GetNodes argument list:
	// repMinGroup, repPerServer, repPerServer, repMinGroup, exploreSlots,
	// unverified on, unverified pct, gradeSMin, proofRounds, probation cutoff,
	// retestSnapshot, UTC day.
	for _, dialect := range []string{"postgres", "sqlite"} {
		q := probeSetQuery(dialect)
		if count := strings.Count(q, "?"); count != 12 {
			t.Errorf("probeSetQuery(%q) placeholder count = %d, want 12", dialect, count)
		}
		if strings.Contains(q, "%!") {
			t.Errorf("probeSetQuery(%q) contains a Sprintf formatting error", dialect)
		}
	}

	sqliteQuery := probeSetQuery("sqlite")
	if !strings.Contains(sqliteQuery, "json_type(d.metadata, '$.path_ok')") {
		t.Error("sqlite probeSetQuery must check verdict types through json_type")
	}
	for _, pgOnly := range []string{"paily_safe_jsonb", "hashtext", "interval '", "make_interval", "string_to_array", "jsonb_typeof", "strpos", "to_char", "::text"} {
		if strings.Contains(sqliteQuery, pgOnly) {
			t.Errorf("sqlite probeSetQuery must not contain %q", pgOnly)
		}
	}

	query := strings.Join(strings.Fields(pgQuery), " ")
	if count := strings.Count(query, verdictPredicate); count != 1 {
		t.Errorf("probeSetQuery must contain exactly one verdict predicate, got %d", count)
	}

	// NOT EXISTS means no direct check carries a boolean verdict only when
	// the verdict predicate is inside that subquery's WHERE. Match balanced
	// parentheses so moving it outside cannot pass a substring assertion.
	const marker = "NOT EXISTS ("
	start := strings.Index(query, marker)
	if start < 0 {
		t.Fatal("probeSetQuery must contain the direct-check NOT EXISTS subquery")
	}
	depth, end := 1, -1
	inString := false
	for i := start + len(marker); i < len(query); i++ {
		if query[i] == '\'' {
			// SQL escapes a quote within a string literal by doubling it.
			if inString && i+1 < len(query) && query[i+1] == '\'' {
				i++
				continue
			}
			inString = !inString
			continue
		}
		if inString {
			continue
		}
		switch query[i] {
		case '(':
			depth++
		case ')':
			depth--
		}
		if depth == 0 {
			end = i + 1
			break
		}
	}
	if end < 0 {
		t.Fatal("probeSetQuery has an unbalanced NOT EXISTS subquery")
	}

	subquery := query[start:end]
	// Anchor the correlated conditions to WHERE, not a JOIN ON clause.
	if !strings.Contains(subquery, "WHERE d.node_id = n.id AND d.source = 'direct'") {
		t.Fatal("NOT EXISTS must filter the correlated direct checks in WHERE")
	}
	remaining := subquery
	for _, predicate := range []string{
		"d.node_id = n.id",
		"d.source = 'direct'",
		verdictPredicate,
	} {
		index := strings.Index(remaining, predicate)
		if index < 0 {
			t.Fatalf("NOT EXISTS must contain %q in predicate order", predicate)
		}
		remaining = remaining[index+len(predicate):]
	}
	// The ordered match inside plus the global count of one also excludes
	// any copy of the verdict predicate outside this NOT EXISTS subquery.
}

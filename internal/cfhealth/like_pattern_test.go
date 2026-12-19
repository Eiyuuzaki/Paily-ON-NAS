package cfhealth

import "testing"

// The pattern is used with ESCAPE '\', so every character LIKE would read as a
// wildcard has to arrive escaped, and the escape character itself first.
func TestLikePatternEscapesWildcards(t *testing.T) {
	cases := map[string]string{
		"example.pages.dev":     "%example.pages.dev%",
		"my_worker.example.com": `%my\_worker.example.com%`,
		"100%.example.com":      `%100\%.example.com%`,
		`a\b.example.com`:       `%a\\b.example.com%`,
	}
	for host, want := range cases {
		if got := LikePattern(host); got != want {
			t.Errorf("LikePattern(%q) = %q, want %q", host, got, want)
		}
	}
}

// Audit C8: the fallback matcher anchors on hostname boundaries.
func TestSuffixPatternBoundaries(t *testing.T) {
	if got := suffixPattern("a_b.example.com"); got != `%.a\_b.example.com` {
		t.Fatalf("suffixPattern = %q", got)
	}
}

package source

import "testing"

func TestEscapeLikePattern(t *testing.T) {
	got := escapeLikePattern(`a_b%c\d`)
	want := `a\_b\%c\\d`
	if got != want {
		t.Fatalf("escapeLikePattern = %q, want %q", got, want)
	}
}

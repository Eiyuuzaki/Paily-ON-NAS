package distribution

import "testing"

func TestNormalizeDedupeServer(t *testing.T) {
	cases := map[string]string{
		"Example.COM.":       "example.com",
		"example.com":        "example.com",
		"[2606:4700:0:0::1]": "2606:4700::1",
		"2606:4700::0001":    "2606:4700::1",
		"::ffff:1.2.3.4":     "1.2.3.4",
	}
	for in, want := range cases {
		if got := normalizeDedupeServer(in); got != want {
			t.Errorf("normalizeDedupeServer(%q) = %q, want %q", in, got, want)
		}
	}
}

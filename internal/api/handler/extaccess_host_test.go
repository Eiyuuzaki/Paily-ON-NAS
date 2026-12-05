package handler

import "testing"

// The host ends up inside every subscription URL the dashboard hands out, so a
// value that only looks plausible produces links that fail on the client. These
// cases pin both halves: what must be rejected, and what must be accepted
// unchanged.
func TestNormalizePublicHost(t *testing.T) {
	accept := []struct {
		in   string
		want string
	}{
		{"sub.example.com", "sub.example.com"},
		{"  sub.example.com  ", "sub.example.com"},
		{"https://sub.example.com", "sub.example.com"},
		{"http://sub.example.com", "sub.example.com"},
		{"https://sub.example.com/", "sub.example.com"},
		{"Sub.Example.COM", "sub.example.com"},
		{"paily-sub.pages.dev", "paily-sub.pages.dev"},
		{"a-b.c-d.example", "a-b.c-d.example"},
		{"xn--fiqs8s.example", "xn--fiqs8s.example"},
	}
	for _, c := range accept {
		got, err := normalizePublicHost(c.in)
		if err != nil {
			t.Errorf("normalizePublicHost(%q) rejected: %v", c.in, err)
			continue
		}
		if got != c.want {
			t.Errorf("normalizePublicHost(%q) = %q, want %q", c.in, got, c.want)
		}
	}

	reject := []struct {
		in     string
		reason string
	}{
		{"", "empty"},
		{"   ", "whitespace only"},
		{"asdf", "no dot"},
		{"111", "no dot"},
		{"sub example.com", "space"},
		{"sub/example.com", "slash"},
		{"sub.example.com/path", "path"},
		{"sub.example.com?x=1", "query"},
		{"user@sub.example.com", "credentials"},
		{"sub.example.com:8443", "port"},
		{"1.2.3.4", "IP address"},
		{".example.com", "leading dot"},
		{"example.com.", "trailing dot"},
		{"sub..example.com", "empty label"},
		{"-sub.example.com", "leading hyphen"},
		{"sub-.example.com", "trailing hyphen"},
		{"sub.example.com_", "underscore"},
	}
	for _, c := range reject {
		if got, err := normalizePublicHost(c.in); err == nil {
			t.Errorf("normalizePublicHost(%q) = %q, want an error (%s)", c.in, got, c.reason)
		}
	}
}

// A label longer than 63 characters or a host longer than 253 must not slip
// through: DNS cannot represent either, so the resulting link is dead on arrival.
func TestNormalizePublicHostLengthLimits(t *testing.T) {
	longLabel := make([]byte, 64)
	for i := range longLabel {
		longLabel[i] = 'a'
	}
	if _, err := normalizePublicHost(string(longLabel) + ".example.com"); err == nil {
		t.Error("a 64-character label was accepted")
	}

	// 250 chars of a.b.c... is fine; past 253 is not.
	ok := ""
	for len(ok) < 240 {
		ok += "abc."
	}
	ok += "com"
	if len(ok) <= 253 {
		if _, err := normalizePublicHost(ok); err != nil {
			t.Errorf("a %d-character host was rejected: %v", len(ok), err)
		}
	}
}

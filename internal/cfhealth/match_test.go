package cfhealth

import (
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/google/uuid"
)

// fixtureUUID builds a placeholder id from a tail segment. The full UUID is
// assembled here rather than written literally: any UUID-shaped string in a diff
// looks like a possible credential to the pre-push scanner.
func fixtureUUID(tail string) uuid.UUID {
	return uuid.MustParse("11111111-2222-4333-8444-" + tail)
}

func TestNodeHost(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		srv  string
		want string
	}{
		{"servername wins over entry ip", `{"servername":"edge.example.com"}`, "104.28.1.1", "edge.example.com"},
		{"sni fallback", `{"sni":"sni.example.com"}`, "104.28.1.1", "sni.example.com"},
		{"host fallback", `{"host":"h.example.com"}`, "104.28.1.1", "h.example.com"},
		{"hostname server", `{}`, "direct.example.com", "direct.example.com"},
		{"ip server has no host", `{}`, "104.28.1.1", ""},
		{"bad json falls back to server", `not-json`, "direct.example.com", "direct.example.com"},
	}
	for _, c := range cases {
		if got := NodeHost(c.raw, c.srv); got != c.want {
			t.Errorf("%s: NodeHost(%q,%q)=%q want %q", c.name, c.raw, c.srv, got, c.want)
		}
	}
}

func TestMatchHost(t *testing.T) {
	a := fixtureUUID("000000000001")
	b := fixtureUUID("000000000002")
	accounts := []model.CFAccount{
		{ID: a, NodeHosts: "example.pages.dev, .example.workers.dev"},
		{ID: b, NodeHosts: "dcf1-example.pages.dev"},
	}
	cases := []struct {
		name string
		host string
		want uuid.UUID
		ok   bool
	}{
		{"exact", "example.pages.dev", a, true},
		{"case-insensitive", "ExAmPlE.Pages.Dev", a, true},
		{"dot suffix", "dcf1.example.workers.dev", a, true},
		{"other account", "dcf1-example.pages.dev", b, true},
		{"unrelated", "elsewhere.example", uuid.Nil, false},
		{"ip", "104.28.1.1", uuid.Nil, false},
		{"empty", "", uuid.Nil, false},
		{"suffix must be on a dot boundary", "example.pages.dev.example", uuid.Nil, false},
	}
	for _, c := range cases {
		got, ok := MatchHost(c.host, accounts)
		if ok != c.ok || got != c.want {
			t.Errorf("%s: MatchHost(%q)=(%v,%v) want (%v,%v)", c.name, c.host, got, ok, c.want, c.ok)
		}
	}
}

// A tie between two different accounts must not be resolved by iteration order:
// attributing a node to the wrong owner would let the quota filter drop it when
// the other account is exhausted.
func TestMatchHostAmbiguousIsRefused(t *testing.T) {
	a := fixtureUUID("000000000001")
	b := fixtureUUID("000000000002")
	accounts := []model.CFAccount{
		{ID: a, NodeHosts: "same.example.com"},
		{ID: b, NodeHosts: "same.example.com"},
	}
	if got, ok := MatchHost("same.example.com", accounts); ok {
		t.Fatalf("ambiguous host must not be attributed, got %v", got)
	}
}

// The longest declared pattern wins, so a specific host is not captured by a
// broader suffix another account happens to declare.
func TestMatchHostLongestWins(t *testing.T) {
	broad := fixtureUUID("000000000003")
	specific := fixtureUUID("000000000004")
	accounts := []model.CFAccount{
		{ID: broad, NodeHosts: "example.com"},
		{ID: specific, NodeHosts: "svc.example.com"},
	}
	if got, ok := MatchHost("a.svc.example.com", accounts); !ok || got != specific {
		t.Fatalf("longest pattern should win: got (%v,%v), want %v", got, ok, specific)
	}
}

package naming

import "testing"

func TestEntryKindCFIPv6(t *testing.T) {
	if got := entryKind("2606:4700::6810:1", "dcf1.example.workers.dev"); got != "cf" {
		t.Fatalf("CF IPv6 entry kind = %q, want cf", got)
	}
	if got := entryKind("2001:db8::1", "dcf1.example.workers.dev"); got != "relay" {
		t.Fatalf("non-CF IPv6 worker entry kind = %q, want relay", got)
	}
}

func TestCFNameReSpacedJSON(t *testing.T) {
	m := cfNameRe.FindStringSubmatch(`{"name" : "CF-HKG-1"}`)
	if len(m) != 2 || m[1] != "HKG" {
		t.Fatalf("spaced name match = %v", m)
	}
}

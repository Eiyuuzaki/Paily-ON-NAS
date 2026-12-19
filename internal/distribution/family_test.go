package distribution

import (
	"context"
	"testing"
)

// An IPv6 literal has no A record to look up: it must be filtered like an
// AAAA-only host, not waved through (audit 2-7).
func TestReachableByFamilyIPLiteral(t *testing.T) {
	if reachableByFamily(context.Background(), "2001:db8::1") {
		t.Fatal("IPv6 literal must not be reachable by IPv4")
	}
	if !reachableByFamily(context.Background(), "192.0.2.1") {
		t.Fatal("IPv4 literal must be reachable by IPv4")
	}
}

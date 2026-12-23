package distribution

import (
	"context"
	"errors"
	"net"
	"testing"
)

// An IPv6 literal has no A record to look up: it must be filtered like an
// AAAA-only host, not waved through (audit 2-7).
func TestReachableByFamilyIPLiteral(t *testing.T) {
	if reachableByFamily(context.Background(), "2001:db8::1") {
		t.Fatal("IPv6 literal must not be reachable by IPv4")
	}
	if !reachableByFamily(context.Background(), "93.184.216.1") {
		t.Fatal("IPv4 literal must be reachable by IPv4")
	}
}

// B1-2: the distribution-side rebinding guard drops a host only on positive
// evidence (a resolved reserved address, mixed answers included); DNS
// errors fail open for both checks. The resolver is stubbed; each case
// uses a unique hostname because the cache is package-global.
func TestReservedDNSClassification(t *testing.T) {
	original := lookupIP
	t.Cleanup(func() { lookupIP = original })

	lookupIP = func(_ context.Context, _, host string) ([]net.IP, error) {
		switch host {
		case "mixed-reserved.example":
			return []net.IP{net.ParseIP("8.8.8.8"), net.ParseIP("100.64.0.1")}, nil
		case "reserved-only.example":
			return []net.IP{net.ParseIP("127.0.0.1")}, nil
		case "dns-error.example":
			return nil, errors.New("lookup failed")
		case "public-reserved-check.example":
			return []net.IP{net.ParseIP("8.8.8.8")}, nil
		default:
			t.Fatalf("unexpected lookup for %s", host)
			return nil, nil
		}
	}

	ctx := context.Background()
	if !resolvesToReserved(ctx, "mixed-reserved.example") || !reachableByFamily(ctx, "mixed-reserved.example") {
		t.Fatal("mixed answers should be reserved and have IPv4")
	}
	if !resolvesToReserved(ctx, "reserved-only.example") {
		t.Fatal("reserved-only answer should be reserved")
	}
	if resolvesToReserved(ctx, "dns-error.example") || !reachableByFamily(ctx, "dns-error.example") {
		t.Fatal("DNS errors should fail open for reserved checks and family reachability")
	}

	lookupCalls := 0
	lookupIP = func(_ context.Context, _, _ string) ([]net.IP, error) {
		lookupCalls++
		return nil, errors.New("literal must not be looked up")
	}
	if !resolvesToReserved(ctx, "100.64.0.1") || lookupCalls != 0 {
		t.Fatal("reserved IP literal should be rejected without DNS lookup")
	}

	lookupIP = func(_ context.Context, _, host string) ([]net.IP, error) {
		if host != "public-reserved-check.example" {
			t.Fatalf("unexpected lookup for %s", host)
		}
		return []net.IP{net.ParseIP("8.8.8.8")}, nil
	}
	if resolvesToReserved(ctx, "public-reserved-check.example") {
		t.Fatal("public hostname should pass")
	}
}

// F1-15: a failing host is re-resolved at most once per negative TTL;
// every call still fails open for both wrapper checks.
func TestLookupFailureIsNegativelyCached(t *testing.T) {
	original := lookupIP
	t.Cleanup(func() { lookupIP = original })

	lookupCalls := 0
	lookupIP = func(_ context.Context, _, _ string) ([]net.IP, error) {
		lookupCalls++
		return nil, errors.New("lookup failed")
	}

	ctx := context.Background()
	const host = "negcache-failure.example"
	if resolvesToReserved(ctx, host) || !reachableByFamily(ctx, host) {
		t.Fatal("DNS failure must fail open")
	}
	if resolvesToReserved(ctx, host) || !reachableByFamily(ctx, host) {
		t.Fatal("cached DNS failure must still fail open")
	}
	if lookupCalls != 1 {
		t.Fatalf("resolver called %d times, want 1 (negative cache)", lookupCalls)
	}
	if _, err := lookupFamily(ctx, host); !errors.Is(err, errFamilyLookupFailed) {
		t.Fatalf("negative-cache error = %v, want errFamilyLookupFailed", err)
	}
}

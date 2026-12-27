package node

import "testing"

func TestNormalizeIdentityServerZoneCasePreserved(t *testing.T) {
	a := NormalizeIdentityServer("FE80::1%Eth0")
	b := NormalizeIdentityServer("fe80::1%eth0")
	if a == b {
		t.Fatalf("zone case folded: %q == %q", a, b)
	}
	if a != "fe80::1%Eth0" {
		t.Fatalf("normalized = %q", a)
	}
	if got := NormalizeIdentityServer("Example.COM."); got != "example.com" {
		t.Fatalf("hostname normalized = %q", got)
	}
}

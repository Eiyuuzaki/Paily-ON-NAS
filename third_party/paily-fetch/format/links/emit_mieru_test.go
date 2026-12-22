package links

import "testing"

func TestEmitMieruRequiresPort(t *testing.T) {
	base := map[string]any{
		"server":   "example.com",
		"username": "user",
		"password": "pass",
	}

	if link, ok := emitMieru(base, "profile"); ok || link != "" {
		t.Fatalf("emitMieru without a port = (%q, %v), want (empty, false)", link, ok)
	}

	withRange := map[string]any{
		"server": "example.com", "username": "user", "password": "pass",
		"port-range": "1000-2000",
	}
	if link, ok := emitMieru(withRange, "profile"); !ok || link == "" {
		t.Fatalf("emitMieru with a port range = (%q, %v), want a link", link, ok)
	}
}

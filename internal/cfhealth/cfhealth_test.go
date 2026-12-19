package cfhealth

import "testing"

// Audit 5-10: HostOf must survive the URL shapes operators paste.
func TestHostOf(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"https://relay.example.com/path", "relay.example.com"},
		{"HTTPS://relay.example.com", "relay.example.com"},
		{"https://user:pass@relay.example.com:8443/x", "relay.example.com"},
		{"relay.example.com", "relay.example.com"},
		{"  https://relay.example.com  ", "relay.example.com"},
		{"https://[2001:db8::1]:443/", "2001:db8::1"},
		{"", ""},
	} {
		if got := HostOf(tc.in); got != tc.want {
			t.Errorf("HostOf(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

package checker

import "testing"

func TestGeoIPResponseMatchesIP(t *testing.T) {
	tests := []struct {
		name    string
		echoed  string
		queried string
		want    bool
	}{
		{name: "empty echo", echoed: "", queried: "1.2.3.4", want: true},
		{name: "identical IPv4", echoed: "1.2.3.4", queried: "1.2.3.4", want: true},
		{name: "IPv4 mapped IPv6", echoed: "::ffff:1.2.3.4", queried: "1.2.3.4", want: true},
		{name: "expanded IPv6", echoed: "2001:0db8:0000:0000:0000:0000:0000:0001", queried: "2001:db8::1", want: true},
		{name: "different address", echoed: "1.2.3.5", queried: "1.2.3.4", want: false},
		{name: "invalid echo", echoed: "not-an-ip", queried: "1.2.3.4", want: false},
		{name: "invalid query", echoed: "1.2.3.4", queried: "not-an-ip", want: false},
	}

	// F1-11: equivalent parsed addresses must preserve valid region evidence.
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := geoIPResponseMatchesIP(tt.echoed, tt.queried); got != tt.want {
				t.Errorf("geoIPResponseMatchesIP(%q, %q) = %v, want %v",
					tt.echoed, tt.queried, got, tt.want)
			}
		})
	}
}

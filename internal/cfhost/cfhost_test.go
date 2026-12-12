package cfhost

import "testing"

func TestIsWorkerHost(t *testing.T) {
	cases := []struct {
		host string
		want bool
	}{
		{"dcf1-example.pages.dev", true},
		{"dcf1.example.workers.dev", true},
		{"DCF1-EXAMPLE.PAGES.DEV", true},
		{" dcf1-example.pages.dev ", true},
		{"example.dpdns.org", false},
		{"www.cloudflare.com", false},
		{"myapp-g9bt.go.altare.global", false},
		{"", false},
	}
	for _, c := range cases {
		if got := IsWorkerHost(c.host); got != c.want {
			t.Errorf("IsWorkerHost(%q) = %v, want %v", c.host, got, c.want)
		}
	}
}

package cfhost

import "testing"

func TestIsWorkerHost(t *testing.T) {
	cases := []struct {
		host string
		want bool
	}{
		{"dcf1-llieowell.pages.dev", true},
		{"dcf1.llieowell.workers.dev", true},
		{"DCF1-LLIEOWELL.PAGES.DEV", true},
		{" dcf1-llieowell.pages.dev ", true},
		{"lencf.dpdns.org", false},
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

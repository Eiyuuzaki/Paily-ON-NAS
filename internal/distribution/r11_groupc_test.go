package distribution

import (
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
)

// R11 group C: unparseable raw fails closed (counts as skip-cert), symmetric
// with isPlaintext, instead of slipping into the secure bucket.
func TestIsSkipCertFailClosedOnMalformedRaw(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want bool
	}{
		{"empty", "", false},
		{"true", `{"skip-cert-verify":true}`, true},
		{"false", `{"skip-cert-verify":false}`, false},
		{"non-bool", `{"skip-cert-verify":"yes"}`, true},
		{"other-field-type-error", `{"skip-cert-verify":false,"tls":"x"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := isSkipCert(&cache.NodeCacheEntry{Raw: tc.raw}); got != tc.want {
				t.Fatalf("isSkipCert(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}

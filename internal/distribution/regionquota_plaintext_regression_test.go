package distribution

import (
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
)

func TestMF9IsPlaintextTransportTLS(t *testing.T) {
	tests := []struct {
		name     string
		protocol string
		raw      string
		want     bool
	}{
		{
			name:     "http with TLS",
			protocol: "http",
			raw:      `{"tls":true}`,
			want:     false,
		},
		{
			name:     "http without TLS field",
			protocol: "http",
			raw:      `{}`,
			want:     true,
		},
		{
			name:     "socks5 with TLS",
			protocol: "socks5",
			raw:      `{"tls":true}`,
			want:     false,
		},
		{
			name:     "socks5 without TLS field",
			protocol: "socks5",
			raw:      `{}`,
			want:     true,
		},
		{
			// VLESS itself does not encrypt the dialled hop. Its encrypted
			// fixture must explicitly enable TLS.
			name:     "vless with TLS",
			protocol: "vless",
			raw:      `{"tls":true}`,
			want:     false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			entry := &cache.NodeCacheEntry{
				Protocol: tt.protocol,
				Raw:      tt.raw,
			}
			if got := isPlaintext(entry); got != tt.want {
				t.Fatalf("isPlaintext(protocol=%q, raw=%s) = %v, want %v",
					tt.protocol, tt.raw, got, tt.want)
			}
		})
	}
}

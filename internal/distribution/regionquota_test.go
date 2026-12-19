package distribution

import (
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
	"github.com/google/uuid"
)

// Cross-review P2-6: EffLatencyMs<=0 is "unknown", not 0 ms — an unmeasured
// node must not beat a measured one in the equal-score tie-break.
func TestBetterTieLatency(t *testing.T) {
	tests := []struct {
		name string
		a    *cache.NodeCacheEntry
		b    *cache.NodeCacheEntry
		want bool
	}{
		{
			name: "measured latency beats unknown",
			a:    &cache.NodeCacheEntry{ID: uuid.New(), SpeedKbps: 100, EffLatencyMs: 0, Server: "a.example.test"},
			b:    &cache.NodeCacheEntry{ID: uuid.New(), SpeedKbps: 100, EffLatencyMs: 50, Server: "b.example.test"},
			want: false,
		},
		{
			name: "unknown loses from the other side too",
			a:    &cache.NodeCacheEntry{ID: uuid.New(), SpeedKbps: 100, EffLatencyMs: 50, Server: "b.example.test"},
			b:    &cache.NodeCacheEntry{ID: uuid.New(), SpeedKbps: 100, EffLatencyMs: 0, Server: "a.example.test"},
			want: true,
		},
		{
			name: "both unknown use server order",
			a:    &cache.NodeCacheEntry{ID: uuid.New(), SpeedKbps: 100, EffLatencyMs: 0, Server: "a.example.test"},
			b:    &cache.NodeCacheEntry{ID: uuid.New(), SpeedKbps: 100, EffLatencyMs: 0, Server: "b.example.test"},
			want: true,
		},
		{
			name: "lower measured latency wins",
			a:    &cache.NodeCacheEntry{ID: uuid.New(), SpeedKbps: 100, EffLatencyMs: 30, Server: "a.example.test"},
			b:    &cache.NodeCacheEntry{ID: uuid.New(), SpeedKbps: 100, EffLatencyMs: 50, Server: "b.example.test"},
			want: true,
		},
		{
			name: "throughput still outranks latency",
			a:    &cache.NodeCacheEntry{ID: uuid.New(), SpeedKbps: 200, EffLatencyMs: 0, Server: "a.example.test"},
			b:    &cache.NodeCacheEntry{ID: uuid.New(), SpeedKbps: 100, EffLatencyMs: 50, Server: "b.example.test"},
			want: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := betterTie(tt.a, tt.b); got != tt.want {
				t.Fatalf("betterTie(a, b) = %v, want %v", got, tt.want)
			}
		})
	}
}

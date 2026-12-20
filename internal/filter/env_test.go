package filter

import (
	"reflect"
	"testing"
)

func TestNewNodeEnvEquivalentInputs(t *testing.T) {
	srcs := []SourceData{
		{
			ID:         "source-1",
			Type:       "subscribe",
			Identifier: "fixture",
			Info:       "fixture source",
			Status:     "active",
			Content:    "fixture content",
			Priority:   2,
		},
	}
	in := NodeEnvInputs{
		Server:         "proxy.example",
		Protocol:       "trojan",
		Password:       "secret",
		Hash:           "node-hash",
		Region:         " jp ",
		Alive:          false,
		Score:          0.75,
		Latency:        42,
		HasLatency:     true,
		SourceIDs:      []string{"source-1"},
		Sources:        BuildSourceInfos(srcs),
		SourcePriority: MaxSourcePriority(srcs),
		RawConfig:      map[string]any{"server": "proxy.example"},
		Streaming:      map[string]bool{"access-chatgpt": true},
	}

	got := NewNodeEnv(in)
	again := NewNodeEnv(in)
	if !reflect.DeepEqual(got, again) {
		t.Fatalf("same inputs produced different environments:\n%+v\n%+v", got, again)
	}
	if got.Password != "secret" || got.Alive || got.Score != 0.75 {
		t.Fatalf("stored fields changed: %+v", got)
	}
	if got.Region != "JP" || got.Latency != 42 {
		t.Fatalf("region/latency=%q/%d", got.Region, got.Latency)
	}
	if got.IsChainEntry {
		t.Fatal("chain-entry status must be false during evaluation")
	}
	if !reflect.DeepEqual(got.Sources, in.Sources) ||
		got.SourcePriority != 2 ||
		!reflect.DeepEqual(got.RawConfig, in.RawConfig) {
		t.Fatalf("source/raw fields changed: %+v", got)
	}
}

func TestNewNodeEnvLatency(t *testing.T) {
	tests := []struct {
		name       string
		latency    int
		hasLatency bool
		want       int
	}{
		{name: "missing", latency: 42, want: -1},
		{name: "zero", latency: 0, hasLatency: true, want: 0},
		{name: "failure", latency: -1, hasLatency: true, want: -1},
		{name: "measured", latency: 42, hasLatency: true, want: 42},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NewNodeEnv(NodeEnvInputs{
				Latency:    tt.latency,
				HasLatency: tt.hasLatency,
			})
			if got.Latency != tt.want {
				t.Fatalf("latency=%d, want %d", got.Latency, tt.want)
			}
		})
	}
}

func TestNewNodeEnvRegionAndAIGate(t *testing.T) {
	tests := []struct {
		region string
		want   string
		access bool
	}{
		{region: " hk ", want: "HK"},
		{region: "cn", want: "CN"},
		{region: "MO", want: "MO"},
		{region: "RU", want: "RU"},
		{region: "IR", want: "IR"},
		{region: "KP", want: "KP"},
		{region: "CU", want: "CU"},
		{region: "SY", want: "SY"},
		{region: " jp ", want: "JP", access: true},
		{region: "hkg", want: "HK", access: false}, // F1-21: alpha-3 maps to alpha-2, HK is AI-gated
		{region: "", access: false},                // fail-closed: unknown region cannot support an access claim
		{region: "1A", access: false},              // fail-closed: unknown region cannot support an access claim
		{region: "UN", want: "UN", access: false},
	}
	for _, tt := range tests {
		t.Run(tt.region, func(t *testing.T) {
			streaming := map[string]bool{
				"access-chatgpt": true,
				"access-netflix": true,
			}
			got := NewNodeEnv(NodeEnvInputs{
				Region:    tt.region,
				Streaming: streaming,
			})
			if got.Region != tt.want {
				t.Fatalf("region=%q, want %q", got.Region, tt.want)
			}
			if got.Streaming["access-chatgpt"] != tt.access {
				t.Fatalf("chatgpt=%v, want %v", got.Streaming["access-chatgpt"], tt.access)
			}
			if !streaming["access-chatgpt"] {
				t.Fatal("constructor mutated the input streaming map")
			}
			got.Streaming["access-netflix"] = false
			if !streaming["access-netflix"] {
				t.Fatal("environment retained the input streaming map")
			}
		})
	}

	if got := NewNodeEnv(NodeEnvInputs{}); got.Streaming != nil {
		t.Fatalf("nil streaming became %v", got.Streaming)
	}
}

func TestBuildSourceInfosAndMaxPriority(t *testing.T) {
	if got := BuildSourceInfos(nil); got != nil {
		t.Fatalf("empty sources=%v, want nil", got)
	}
	if got := MaxSourcePriority(nil); got != 0 {
		t.Fatalf("empty priority=%d, want 0", got)
	}

	srcs := []SourceData{
		{
			ID:         "source-1",
			Type:       "subscribe",
			Identifier: "first",
			Info:       "info",
			Status:     "active",
			Content:    "content",
			Priority:   1,
		},
		{ID: "source-2", Type: "node", Status: "dead", Priority: 2},
		{ID: "source-3", Priority: 0},
	}
	want := []SourceInfo{
		{
			ID:         "source-1",
			Type:       "subscribe",
			Identifier: "first",
			Info:       "info",
			Status:     "active",
			Content:    "content",
			Priority:   1,
		},
		{ID: "source-2", Type: "node", Status: "dead", Priority: 2},
		{ID: "source-3", Priority: 0},
	}
	if got := BuildSourceInfos(srcs); !reflect.DeepEqual(got, want) {
		t.Fatalf("sources=%+v, want %+v", got, want)
	}
	if got := MaxSourcePriority(srcs); got != 2 {
		t.Fatalf("priority=%d, want 2", got)
	}
}

func TestRewriteIPv6RawServer(t *testing.T) {
	tests := []struct {
		name    string
		raw     map[string]any
		server  string
		want    any
		rewrite bool
	}{
		{
			name:    "IPv6 raw server and IPv4 node server",
			raw:     map[string]any{"server": "2001:db8::1", "port": 443},
			server:  "192.0.2.1",
			want:    "192.0.2.1",
			rewrite: true,
		},
		{
			name:   "IPv4 raw server",
			raw:    map[string]any{"server": "192.0.2.2"},
			server: "192.0.2.1",
			want:   "192.0.2.2",
		},
		{
			name:   "hostname raw server",
			raw:    map[string]any{"server": "node.example"},
			server: "192.0.2.1",
			want:   "node.example",
		},
		{
			name:   "IPv6 node server",
			raw:    map[string]any{"server": "2001:db8::1"},
			server: "2001:db8::2",
			want:   "2001:db8::1",
		},
		{
			name:   "missing raw server",
			raw:    map[string]any{"port": 443},
			server: "192.0.2.1",
		},
		{
			name:   "nil raw",
			server: "192.0.2.1",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			originalServer, originalHasServer := tt.raw["server"]
			originalLen := len(tt.raw)

			out := RewriteIPv6RawServer(tt.raw, tt.server)
			if got := out["server"]; got != tt.want {
				t.Fatalf("server = %v, want %v", got, tt.want)
			}
			if len(out) != originalLen {
				t.Fatalf("output length = %d, want %d", len(out), originalLen)
			}

			gotServer, gotHasServer := tt.raw["server"]
			if gotServer != originalServer || gotHasServer != originalHasServer {
				t.Fatalf("input server changed: got %v, want %v", gotServer, originalServer)
			}
			if len(tt.raw) != originalLen {
				t.Fatalf("input length changed: got %d, want %d", len(tt.raw), originalLen)
			}

			if tt.raw == nil {
				if out != nil {
					t.Fatal("nil input must return nil")
				}
				return
			}

			// F1-2: rewrites copy; unchanged configs retain their original map.
			const marker = "_f1_2_test_marker"
			out[marker] = true
			_, inputHasMarker := tt.raw[marker]
			if tt.rewrite && inputHasMarker {
				t.Fatal("rewritten output shares its top-level map with input")
			}
			if !tt.rewrite && !inputHasMarker {
				t.Fatal("unchanged output should retain the input map")
			}
		})
	}
}

func TestNewNodeEnvRewritesIPv6RawServer(t *testing.T) {
	raw := map[string]any{"server": "2001:db8::1"}
	env := NewNodeEnv(NodeEnvInputs{
		Server:    "192.0.2.1",
		RawConfig: raw,
	})

	if got := env.RawConfig["server"]; got != "192.0.2.1" {
		t.Fatalf("env raw server = %v, want 192.0.2.1", got)
	}
	if got := raw["server"]; got != "2001:db8::1" {
		t.Fatalf("input raw server changed: %v", got)
	}
}

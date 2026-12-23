package handler

import (
	"reflect"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/filter"
)

// Preview/search must build the same environment distribution builds for the
// same node, or an expression tuned in preview selects a different set at
// rebuild time (A-02). The rebuild side is reproduced here with the inputs
// rebuild.go passes to filter.NewNodeEnv.
func TestHandlerNodeEnvMatchesDistributionEnv(t *testing.T) {
	sources := indexNodeFilterSources([]nodeFilterSourceRow{
		{
			ID:         "source-1",
			Type:       "subscribe",
			Identifier: "first",
			Info:       "fixture info",
			Status:     "active",
			Content:    "fixture content",
			Priority:   1,
		},
		{
			ID:         "source-2",
			Type:       "node",
			Identifier: "second",
			Status:     "dead",
			Priority:   2,
		},
	})
	ids := []string{"source-2", "source-1"}
	n := model.Node{
		Server:   "proxy.example",
		Protocol: "trojan",
		Password: "secret",
		Hash:     "node-hash",
		Region:   "hk",
		Alive:    true,
		Score:    0.75,
		Raw:      `{"server":"proxy.example","password":"secret"}`,
	}

	// No initial-check row: latency must read as the -1 sentinel on both paths.
	got := handlerNodeEnv(n, ids, sources, 0, false, `{"access-chatgpt":true}`)

	srcs := sourceDataForIDs(ids, sources)
	want := filter.NewNodeEnv(filter.NodeEnvInputs{
		Server:         n.Server,
		Protocol:       n.Protocol,
		Password:       n.Password,
		Hash:           n.Hash,
		Region:         n.Region,
		Alive:          n.Alive,
		Score:          n.Score,
		Latency:        0,
		HasLatency:     false,
		SourceIDs:      ids,
		Sources:        filter.BuildSourceInfos(srcs),
		SourcePriority: filter.MaxSourcePriority(srcs),
		RawConfig:      parseNodeRaw(n.Raw),
		Streaming:      map[string]bool{"access-chatgpt": true},
	})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("handler env differs from distribution env:\ngot  %+v\nwant %+v", got, want)
	}
	if got.Latency != -1 || got.Region != "HK" || got.SourcePriority != 2 {
		t.Fatalf("sentinel/region/priority = %d/%q/%d", got.Latency, got.Region, got.SourcePriority)
	}
	if len(got.Sources) != 2 || got.Sources[0].ID != "source-1" || got.Sources[1].ID != "source-2" {
		t.Fatalf("sorted source order changed: %+v", got.Sources)
	}
	// HK is AI-gated: preview must not report ChatGPT access distribution hides.
	if got.Streaming["access-chatgpt"] {
		t.Fatal("AI gate not applied on handler path")
	}

	// The expressions that used to diverge must now agree.
	for expr, want := range map[string]bool{
		`Password != ""`:                         true,
		`len(Sources) == 2`:                      true,
		`SourcePriority == 2`:                    true,
		`Latency == -1`:                          true,
		`Region == "HK"`:                         true,
		`Streaming["access-chatgpt"]`:            false,
		`RawConfig["server"] == "proxy.example"`: true,
	} {
		ok, err := filter.EvalBool(expr, got)
		if err != nil {
			t.Fatalf("EvalBool(%q): %v", expr, err)
		}
		if ok != want {
			t.Errorf("EvalBool(%q) = %v, want %v", expr, ok, want)
		}
	}
}

func TestHandlerNodeEnvPreservesStoredLatency(t *testing.T) {
	for _, latency := range []int{0, -1, 42} {
		env := handlerNodeEnv(model.Node{}, nil, nil, latency, true, "")
		if env.Latency != latency {
			t.Fatalf("latency %d became %d", latency, env.Latency)
		}
	}
}

func TestHandlerNodeEnvMissingSourceRow(t *testing.T) {
	sources := indexNodeFilterSources([]nodeFilterSourceRow{
		{ID: "present", Priority: 1},
	})
	env := handlerNodeEnv(model.Node{}, []string{"missing", "present"}, sources, 0, false, "")
	if len(env.SourceIDs) != 2 {
		t.Fatalf("source IDs=%v", env.SourceIDs)
	}
	if len(env.Sources) != 1 || env.Sources[0].ID != "present" {
		t.Fatalf("source details=%+v", env.Sources)
	}
	if env.SourcePriority != 1 {
		t.Fatalf("priority=%d, want 1", env.SourcePriority)
	}
}

func TestParseNodeRawRejectsPartialConfig(t *testing.T) {
	for _, raw := range []string{
		"",
		`{"server":"proxy.example",`,
		`{"server":"proxy.example","port":}`,
		`[]`,
		`null`,
	} {
		if got := parseNodeRaw(raw); got != nil {
			t.Fatalf("raw %q produced partial config %v", raw, got)
		}
	}
}

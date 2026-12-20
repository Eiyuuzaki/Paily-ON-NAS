package naming

import (
	"context"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
)

func TestValidateTemplate(t *testing.T) {
	tests := []struct {
		name    string
		tpl     string
		wantErr bool
	}{
		{name: "default", tpl: defaultTemplate},
		{name: "region and seq", tpl: `node.region + " " + node.seq`},
		{name: "constant", tpl: `"node"`},
		{
			name: "populated sample",
			tpl: `(node.region == "HK" && node.region_flag != "" && node.grade == "S" &&
				node.confidence != "" && node.score == 0.9 && node.seq == "01" &&
				node.server != "" && node.speed == "18M" && node.entry_kind == "" &&
				node.protocol != "" && node.alive && node.streaming["Netflix"] &&
				node.sponsor == "sample" && node.source_priority == 1 &&
				node.entry_region == "HK" && node.entry_flag != "" &&
				unlock_flags == "Netflix" && filter_mode == "mark") ? "sample" : ""`,
		},
		{name: "syntax", tpl: `node.region[`, wantErr: true},
		{name: "evaluation", tpl: `int("not a number")`, wantErr: true},
		{name: "number", tpl: `node.score`, wantErr: true},
		{name: "bool", tpl: `node.alive`, wantErr: true},
		{name: "map", tpl: `node.streaming`, wantErr: true},
		{name: "empty", tpl: `""`, wantErr: true},
		{name: "whitespace", tpl: `" \t\n "`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := ValidateTemplate(tt.tpl); (err != nil) != tt.wantErr {
				t.Fatalf("ValidateTemplate() = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestRenderTemplateFallback(t *testing.T) {
	n, err := node.New(map[string]any{
		"name": "sample", "type": "vless", "server": "sample.example",
		"port": 443, "uuid": "00000000-0000-0000-0000-000000000001",
		"tls": true,
	})
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}
	entry := &cache.NodeCacheEntry{
		ProxyNode: n,
		Region:    "HK",
		Server:    "sample.example",
		Protocol:  "vless",
		Score:     0.9,
		Alive:     true,
	}
	tests := []struct {
		name string
		tpl  string
		want string
	}{
		{name: "compile error", tpl: `node.region[`, want: "HK 01"},
		{name: "evaluation error", tpl: `int("not a number")`, want: "HK 01"},
		{name: "empty", tpl: `""`, want: "HK 01"},
		{name: "whitespace", tpl: `" \t\n "`, want: "HK 01"},
		{name: "lenient runtime", tpl: `42`, want: "42"},
		{name: "valid", tpl: `node.region + "-" + node.seq`, want: "HK-01"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &NameConfig{
				GradeS: 0.85, GradeA: 0.78, GradeB: 0.60, GradeC: 0.35,
				Template: tt.tpl,
			}
			got := Render(context.Background(), entry, 1, "", "mark", "common", cfg)
			if got != tt.want {
				t.Fatalf("Render() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRenderDefaultTemplateEmptyGradeHasNoLeadingSeparator(t *testing.T) {
	n, err := node.New(map[string]any{
		"name": "sample", "type": "vless", "server": "sample.example",
		"port": 443, "uuid": "00000000-0000-0000-0000-000000000001",
		"tls": true,
	})
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}
	entry := &cache.NodeCacheEntry{
		ProxyNode: n,
		Region:    "HK",
		Server:    "sample.example",
		Protocol:  "vless",
		Score:     0,
		Alive:     true,
	}
	for _, tpl := range []string{defaultTemplate, legacyDefaultTemplate} {
		cfg := &NameConfig{
			GradeS: 0.85, GradeA: 0.78, GradeB: 0.60, GradeC: 0.35,
			Template: tpl,
		}
		got := Render(context.Background(), entry, 1, "", "mark", "common", cfg)
		if strings.HasPrefix(got, "·") || strings.HasPrefix(got, " ") || strings.Contains(got, " · ") {
			t.Fatalf("Render(empty grade) = %q, want no orphan separator", got)
		}
		if !strings.HasSuffix(got, "HK 01") {
			t.Fatalf("Render(empty grade) = %q, want HK 01 suffix", got)
		}
	}
}

func TestGradeFromScore(t *testing.T) {
	tests := []struct {
		score float64
		want  string
	}{
		{score: -0.1, want: ""},
		{score: 0, want: ""},
		{score: 0.01, want: "D"},
		{score: 0.34, want: "D"},
		{score: 0.35, want: "C"},
		{score: 0.59, want: "C"},
		{score: 0.60, want: "B"},
		{score: 0.77, want: "B"},
		{score: 0.78, want: "A"},
		{score: 0.84, want: "A"},
		{score: 0.85, want: "S"},
		{score: 1, want: "S"},
	}
	for _, tt := range tests {
		if got := gradeFromScore(tt.score, 0.85, 0.78, 0.60, 0.35); got != tt.want {
			t.Errorf("gradeFromScore(%v) = %q, want %q", tt.score, got, tt.want)
		}
	}
}

func TestNodeGradePrefersStoredGrade(t *testing.T) {
	entry := &cache.NodeCacheEntry{Score: 0, Grade: "A"}
	if got := nodeGrade(entry, 0.85, 0.78, 0.60, 0.35); got != "A" {
		t.Fatalf("nodeGrade() = %q, want stored grade A", got)
	}
}

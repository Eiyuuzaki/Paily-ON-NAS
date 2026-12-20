package links

import (
	"errors"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
)

func TestGeneratorEmittedNamesExcludesUnencoded(t *testing.T) {
	good, err := node.New(map[string]any{
		"name": "good", "type": "vless", "server": "example.com",
		"port": 443, "uuid": "11111111-1111-4111-8111-111111111111",
	})
	if err != nil {
		t.Fatal(err)
	}
	bad, err := node.New(map[string]any{
		"name": "bad", "type": "ss", "server": "example.com",
		"port": 443, "cipher": "aes-128-gcm",
	})
	if err != nil {
		t.Fatal(err)
	}
	var g Generator
	g.Push(good, "node-good")
	g.Push(bad, "node-bad")
	if _, err := g.Generate(nil); err != nil {
		t.Fatal(err)
	}
	got := g.EmittedNames()
	if len(got) != 1 || got[0] != "node-good" {
		t.Fatalf("EmittedNames() = %v, want [node-good]", got)
	}
}

func TestGeneratorGenerate(t *testing.T) {
	tests := []struct {
		name        string
		raw         map[string]any
		skipFirst   bool
		wantNoLinks bool
		wantCount   int
	}{
		{
			name: "unemittable",
			raw: map[string]any{
				"name":   "test",
				"type":   "ss",
				"server": "example.com",
				"port":   443,
				"cipher": "aes-128-gcm",
			},
			wantNoLinks: true,
		},
		{
			name: "skipped",
			raw: map[string]any{
				"name":   "test",
				"type":   "snell",
				"server": "example.com",
				"port":   443,
				"psk":    "test-psk",
			},
		},
		{name: "empty"},
		{
			name: "vless",
			raw: map[string]any{
				"name":   "test",
				"type":   "vless",
				"server": "example.com",
				"port":   443,
				"uuid":   "11111111-1111-4111-8111-111111111111",
			},
			wantCount: 1,
		},
		{
			name: "skipped-and-unemittable",
			raw: map[string]any{
				"name":   "test",
				"type":   "ss",
				"server": "example.com",
				"port":   443,
				"cipher": "aes-128-gcm",
			},
			skipFirst:   true,
			wantNoLinks: true,
		},
		{
			name: "skipped-and-vless",
			raw: map[string]any{
				"name":   "test",
				"type":   "vless",
				"server": "example.com",
				"port":   443,
				"uuid":   "11111111-1111-4111-8111-111111111111",
			},
			skipFirst: true,
			wantCount: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var g Generator
			if tt.skipFirst {
				n, err := node.New(map[string]any{
					"name": "skipped", "type": "snell", "server": "example.com",
					"port": 443, "psk": "test-psk",
				})
				if err != nil {
					t.Fatal(err)
				}
				g.Push(n, "")
			}
			if tt.raw != nil {
				n, err := node.New(tt.raw)
				if err != nil {
					t.Fatal(err)
				}
				g.Push(n, "")
			}
			if got := g.EntryCount(); got != 0 {
				t.Fatalf("EntryCount() before Generate = %d, want 0", got)
			}
			output, err := g.Generate(nil)
			if tt.wantNoLinks {
				if !errors.Is(err, ErrNoLinksEmitted) {
					t.Fatalf("Generate() error = %v, want ErrNoLinksEmitted", err)
				}
				if !strings.Contains(err.Error(), "pushed=1, emitted=0") {
					t.Fatalf("Generate() error = %v, want only the link-capable push counted", err)
				}
			} else if err != nil {
				t.Fatalf("Generate() error = %v", err)
			}
			if got := g.EntryCount(); got != tt.wantCount {
				t.Fatalf("EntryCount() = %d, want %d", got, tt.wantCount)
			}
			if (len(output) > 0) != (tt.wantCount > 0) {
				t.Fatalf("Generate() output = %q, wantCount = %d", output, tt.wantCount)
			}
		})
	}
}

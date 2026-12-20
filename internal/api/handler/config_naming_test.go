package handler

import (
	"strings"
	"testing"
)

func TestValidateNodeNameTemplate(t *testing.T) {
	tests := []struct {
		name     string
		incoming map[string]string
		wantErr  bool
	}{
		{name: "absent"},
		{name: "empty", incoming: map[string]string{"node_name_template": ""}},
		{name: "whitespace", incoming: map[string]string{"node_name_template": " \t\n"}},
		{name: "valid", incoming: map[string]string{"node_name_template": `node.region + " " + node.seq`}},
		{name: "constant", incoming: map[string]string{"node_name_template": `"node"`}},
		{name: "syntax", incoming: map[string]string{"node_name_template": `node.region[`}, wantErr: true},
		{name: "number", incoming: map[string]string{"node_name_template": `node.score`}, wantErr: true},
		{name: "bool", incoming: map[string]string{"node_name_template": `node.alive`}, wantErr: true},
		{name: "empty result", incoming: map[string]string{"node_name_template": `""`}, wantErr: true},
		{name: "blank result", incoming: map[string]string{"node_name_template": `" \t "`}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateNodeNameTemplate(tt.incoming)
			if (err != nil) != tt.wantErr {
				t.Fatalf("validateNodeNameTemplate() = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil && !strings.HasPrefix(err.Error(), "node_name_template: ") {
				t.Fatalf("missing config key context: %v", err)
			}
		})
	}
}

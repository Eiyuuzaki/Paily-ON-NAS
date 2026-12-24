package clash

import (
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/internal/format"
)

func TestParseConfigR19(t *testing.T) {
	for _, input := range []string{
		`{"templte":"x"}`,
		`{"template":"a","template":""}`,
		`{"template":"a","Template":""}`,
		`[]`,
		`{"template":"a"} {}`,
	} {
		t.Run(input, func(t *testing.T) {
			if _, err := parseConfig(format.FormatConfig(input)); err == nil {
				t.Fatalf("parseConfig(%q) succeeded; want error", input)
			}
		})
	}

	for _, input := range []string{`{"template":"a"}`, `{"Template":"a"}`} {
		t.Run(input, func(t *testing.T) {
			got, err := parseConfig(format.FormatConfig(input))
			if err != nil {
				t.Fatalf("parseConfig(%q): %v", input, err)
			}
			if got.Template != "a" {
				t.Fatalf("Template = %q; want %q", got.Template, "a")
			}
		})
	}

	if _, err := parseConfig(nil); err != nil {
		t.Fatalf("parseConfig(nil): %v", err)
	}
}

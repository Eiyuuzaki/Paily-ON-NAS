package filter

import "testing"

func TestEvalStringStrict(t *testing.T) {
	tests := []struct {
		name       string
		expression string
		want       string
		wantErr    bool
	}{
		{name: "string", expression: `"HK 01"`, want: "HK 01"},
		{name: "empty string", expression: `""`, want: ""},
		{name: "number", expression: `42`, wantErr: true},
		{name: "bool", expression: `true`, wantErr: true},
		{name: "array", expression: `[1, 2]`, wantErr: true},
		{name: "syntax", expression: `"unfinished`, wantErr: true},
		{name: "evaluation", expression: `int("not a number")`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := EvalStringStrict(tt.expression, nil)
			if (err != nil) != tt.wantErr {
				t.Fatalf("EvalStringStrict() = %q, %v; wantErr %v", got, err, tt.wantErr)
			}
			if err == nil && got != tt.want {
				t.Fatalf("EvalStringStrict() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestEvalStringStrictDoesNotChangeLenientCacheBehavior(t *testing.T) {
	if _, err := EvalStringStrict(`42`, nil); err == nil {
		t.Fatal("strict evaluation accepted a number")
	}
	if got, err := EvalString(`42`, nil); err != nil || got != "42" {
		t.Fatalf("lenient evaluation = %q, %v; want %q", got, err, "42")
	}
	if _, err := EvalStringStrict(`42`, nil); err == nil {
		t.Fatal("lenient evaluation made a cached number pass strict validation")
	}
}

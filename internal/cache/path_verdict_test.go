package cache

import "testing"

// A node's data-path verdict decides whether distribution ships it, so the
// three states must stay distinct: never probed, probed and working, probed and
// failing. Collapsing "never probed" into "failing" would drop every fresh
// ingest, because the verifier has not reached it yet.
//
// Context: measured 2026-12-05, a node held score 1.000 with 78 ms while every
// real request failed with "unexpected status: 404 Not Found". Latency probing
// stops at the transport and cannot see that.
func TestParsePathVerdict(t *testing.T) {
	cases := []struct {
		name        string
		metadata    string
		wantChecked bool
		wantOK      bool
	}{
		{"empty metadata is unverified", "", false, false},
		{"empty object is unverified", "{}", false, false},
		{"unrelated keys are unverified", `{"region":"HK"}`, false, false},
		{"verified and working", `{"path_ok":true,"path_latency_ms":120}`, true, true},
		{"verified and failing", `{"path_ok":false,"path_fail_reason":"timeout"}`, true, false},
		{"malformed json is unverified", `{"path_ok":`, false, false},
		{"null value is unverified", `{"path_ok":null}`, false, false},
		{"unknown string is unverified", `{"path_ok":"unknown"}`, false, false},
		{"boolean string is unverified", `{"path_ok":"true"}`, false, false},
		{"number is unverified", `{"path_ok":1}`, false, false},
		{"object is unverified", `{"path_ok":{}}`, false, false},
		{"array is unverified", `{"path_ok":[]}`, false, false},
	}
	for _, c := range cases {
		checked, ok := ParsePathVerdict(c.metadata)
		if checked != c.wantChecked || ok != c.wantOK {
			t.Errorf("%s: ParsePathVerdict(%q) = (%v, %v), want (%v, %v)",
				c.name, c.metadata, checked, ok, c.wantChecked, c.wantOK)
		}
	}
}

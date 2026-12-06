package links

import (
	"net/url"
	"testing"
)

// url.Values.Encode escapes the value. Escaping it first shipped the list
// percent-encoded twice, and a reader that decodes once was left with
// h2%2Chttp%2F1.1 instead of h2,http/1.1.
func TestSetTLSParamsEncodesALPNOnce(t *testing.T) {
	q := url.Values{}
	setTLSParams(q, map[string]any{"alpn": []any{"h2", "http/1.1"}}, "sni")
	got, err := url.ParseQuery(q.Encode())
	if err != nil {
		t.Fatalf("re-parse encoded query: %v", err)
	}
	if want := "h2,http/1.1"; got.Get("alpn") != want {
		t.Fatalf("alpn round-trips as %q, want %q (encoded form %q)", got.Get("alpn"), want, q.Encode())
	}
}

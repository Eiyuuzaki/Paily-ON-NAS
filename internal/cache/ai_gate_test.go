package cache

import "testing"

// P1-C: the AI gate filters the verdict at read time instead of rewriting the
// historical measurement rows.
func TestApplyAIGateClearsUnsupportedRegion(t *testing.T) {
	s := map[string]bool{"access-chatgpt": true}
	applyAIGate("HK", s)
	if s["access-chatgpt"] {
		t.Fatal("HK is not served by OpenAI: access-chatgpt must read false")
	}
	u := map[string]bool{"access-chatgpt": true}
	applyAIGate("US", u)
	if !u["access-chatgpt"] {
		t.Fatal("US verdict must be left alone")
	}
	var nilMap map[string]bool
	applyAIGate("HK", nilMap) // must not panic
}

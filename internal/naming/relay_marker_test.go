package naming

import (
	"strings"
	"testing"
)

// The relay marker must not be glued to the speed number.
//
// "34MR" reads as one unit and hides that R means relay; the two describe
// different things — the number is the measured throughput of the entry, R says
// the dial target is a third-party relay rather than a Cloudflare anycast
// address. A space keeps them separable at a glance.
func TestDefaultTemplateSeparatesRelayMarker(t *testing.T) {
	glued := `node.speed + (node.entry_kind == "relay" ? "R" : "")`
	if strings.Contains(defaultTemplate, glued) {
		t.Fatal("the relay marker is glued to the speed number again; render it as a separate token")
	}
	spaced := `(node.entry_kind == "relay" ? " R" : "")`
	if !strings.Contains(defaultTemplate, spaced) {
		t.Fatalf("the relay marker is not emitted as a space-separated token: %s", defaultTemplate)
	}
}

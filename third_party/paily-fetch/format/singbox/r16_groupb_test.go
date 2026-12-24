package singbox

import (
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/internal/format"
)

func TestR16GroupBParseConfigObject(t *testing.T) {
	if _, err := parseConfig(format.FormatConfig(`null`)); err == nil {
		t.Fatal("null config must be rejected")
	}
	if _, err := parseConfig(format.FormatConfig(`{}`)); err != nil {
		t.Fatalf("empty object: %v", err)
	}
	if _, err := parseConfig(nil); err != nil {
		t.Fatalf("nil config: %v", err)
	}
}

func TestR16GroupBPluginOptionEscaping(t *testing.T) {
	if got := ssPluginOptsString("v2ray-plugin", map[string]any{"path": `/ws;a=b\c`}); got != `path=/ws\;a\=b\\c` {
		t.Fatalf("escaped path = %q", got)
	}
	if got := ssPluginOptsString("v2ray-plugin", map[string]any{"path": "/ws"}); got != "path=/ws" {
		t.Fatalf("plain path = %q", got)
	}
	if got := ssPluginOptsString("obfs", map[string]any{"host": "edge;example.com"}); got != `obfs-host=edge\;example.com` {
		t.Fatalf("escaped host = %q", got)
	}
}

func TestR16GroupBNormalizedHeaderEntry(t *testing.T) {
	for _, key := range []string{"Bad Name", "X-Test:"} {
		if _, ok := normalizedHeaderEntry(key, "value"); ok {
			t.Errorf("accepted invalid header name %q", key)
		}
	}
	if _, ok := normalizedHeaderEntry("X-Test", "v\r\nInjected: 1"); ok {
		t.Fatal("accepted control characters in header value")
	}
	if _, ok := normalizedHeaderEntry("X-Test", "normal\tvalue"); !ok {
		t.Fatal("rejected valid header")
	}
}

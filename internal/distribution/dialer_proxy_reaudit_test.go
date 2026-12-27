package distribution

import (
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
)

// A source-supplied dialer-proxy names a proxy in the source's config;
// distribution renaming orphans it, and mihomo then rejects the whole
// clash subscription while sing-box/links dial direct. With no chain
// entry assigned it must be stripped, not passed through.
func TestApplyChainStripsSourceDialerProxy(t *testing.T) {
	for _, key := range []string{"dialer-proxy", "Dialer-Proxy", "dialer_proxy"} {
		orig := map[string]any{"name": "n", "type": "vless", "server": "exit.example", "port": 443, key: "source-relay"}
		out := applyChain(orig, "")
		if hasDialerProxy(out) {
			t.Fatalf("key %q: source dialer-proxy survived: %v", key, out)
		}
		if _, leaked := orig[key]; !leaked {
			t.Fatalf("key %q: input map was mutated: %v", key, orig)
		}
	}
}

// An assigned chain entry replaces (never merges with) the source value.
func TestApplyChainAssignedEntryReplacesSourceDialerProxy(t *testing.T) {
	orig := map[string]any{"name": "n", "type": "vless", "dialer_proxy": "source-relay"}
	out := applyChain(orig, "relay-1")
	if out["dialer-proxy"] != "relay-1" {
		t.Fatalf("assigned entry missing: %v", out)
	}
	if _, ok := out["dialer_proxy"]; ok {
		t.Fatalf("source variant survived alongside assigned entry: %v", out)
	}
}

func TestProxyWithChainStripsStoredDialerProxy(t *testing.T) {
	orig, err := node.New(map[string]any{
		"name": "n", "type": "vless", "server": "exit.example", "port": 443,
		"uuid": "11111111-1111-4111-8111-111111111111", "dialer-proxy": "source-relay",
	})
	if err != nil {
		t.Fatal(err)
	}
	got := proxyWithChain(orig, "")
	if hasDialerProxy(got.ClashMap()) {
		t.Fatalf("stored dialer-proxy survived distribution: %v", got.ClashMap())
	}
	if !hasDialerProxy(orig.ClashMap()) {
		t.Fatal("cached original was mutated")
	}
	// No field to strip and no entry: the shared original is reused.
	clean, err := node.New(map[string]any{
		"name": "n", "type": "vless", "server": "exit.example", "port": 443,
		"uuid": "11111111-1111-4111-8111-111111111111",
	})
	if err != nil {
		t.Fatal(err)
	}
	if proxyWithChain(clean, "") != clean {
		t.Fatal("clean node should not be cloned")
	}
}

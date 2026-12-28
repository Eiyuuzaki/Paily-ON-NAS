package clash

import (
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
)

func dialerTestProxy(t *testing.T, name string, extra map[string]any) *node.ProxyNode {
	t.Helper()
	raw := map[string]any{
		"name": name, "type": "vless", "server": "exit.example", "port": 443,
		"uuid": "11111111-1111-4111-8111-111111111111",
	}
	for k, v := range extra {
		raw[k] = v
	}
	n, err := node.New(raw)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// A dialer-proxy that resolves to no emitted leaf/group (source relay
// orphaned by renaming, self-reference, non-string) must be dropped
// per-node instead of poisoning the whole mihomo config; references to
// emitted leaves and built-ins stay.
func TestGenerateStripsDanglingDialerProxy(t *testing.T) {
	g := &Generator{}
	g.Push(dialerTestProxy(t, "relay", nil), "relay")
	g.Push(dialerTestProxy(t, "chained", map[string]any{"dialer-proxy": "relay"}), "chained")
	g.Push(dialerTestProxy(t, "direct", map[string]any{"dialer-proxy": "DIRECT"}), "direct")
	g.Push(dialerTestProxy(t, "orphan", map[string]any{"dialer-proxy": "source-relay"}), "orphan")
	g.Push(dialerTestProxy(t, "selfref", map[string]any{"dialer-proxy": "selfref"}), "selfref")
	g.Push(dialerTestProxy(t, "variant", map[string]any{"dialer_proxy": "relay"}), "variant")

	data, err := g.Generate(nil)
	if err != nil {
		t.Fatal(err)
	}
	out := string(data)
	if strings.Contains(out, "source-relay") || strings.Contains(out, "dialer_proxy") {
		t.Fatalf("dangling/variant dialer-proxy survived:\n%s", out)
	}
	if !strings.Contains(out, "dialer-proxy: relay") {
		t.Fatalf("valid leaf reference dropped:\n%s", out)
	}
	if !strings.Contains(out, "dialer-proxy: DIRECT") {
		t.Fatalf("built-in reference dropped:\n%s", out)
	}
	if strings.Count(out, "dialer-proxy") != 2 {
		t.Fatalf("want exactly the 2 resolvable references:\n%s", out)
	}
}

// A dialer-proxy cycle (A through B, B through A) resolves by name but
// cannot be dialled; exactly the cycle-closing edge is stripped and
// the rest of the chain survives.
func TestGenerateStripsDialerProxyCycle(t *testing.T) {
	g := &Generator{}
	g.Push(dialerTestProxy(t, "a-node", map[string]any{"dialer-proxy": "b-node"}), "a-node")
	g.Push(dialerTestProxy(t, "b-node", map[string]any{"dialer-proxy": "a-node"}), "b-node")
	g.Push(dialerTestProxy(t, "c-node", map[string]any{"dialer-proxy": "a-node"}), "c-node")
	g.Push(dialerTestProxy(t, "d-node", map[string]any{"dialer-proxy": "e-node"}), "d-node")
	g.Push(dialerTestProxy(t, "e-node", map[string]any{"dialer-proxy": "f-node"}), "e-node")
	g.Push(dialerTestProxy(t, "f-node", map[string]any{"dialer-proxy": "d-node"}), "f-node")

	data, err := g.Generate(nil)
	if err != nil {
		t.Fatal(err)
	}
	out := string(data)
	// a->b kept, b->a stripped, c->a kept; d->e, e->f kept, f->d stripped.
	if got := strings.Count(out, "dialer-proxy"); got != 4 {
		t.Fatalf("want 4 surviving dialer-proxy edges, got %d:\n%s", got, out)
	}
	if !strings.Contains(out, "dialer-proxy: b-node") || !strings.Contains(out, "dialer-proxy: a-node") {
		t.Fatalf("non-closing cycle edges dropped:\n%s", out)
	}
}

package distribution

import (
	"errors"

	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/format"
	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/format/links"
	node "github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
)

// capTotalNodes applies dist_max_nodes, the brake on how many entries one
// subscription may carry. max <= 0 means no cap.
//
// The selection is region-contiguous and ordered by regional quality, so the
// tail is the weakest material: trimming from there keeps the best regions
// whole and drops the last region first. Every entry costs a client url-test
// probe per interval, which is why an uncapped subscription is a quota
// problem and not just a long list.
//
// Until 2026-12-07 the value was read on every request and only logged, so
// lowering it changed nothing.
func capTotalNodes(selected []SelectedNode, max int) []SelectedNode {
	if max <= 0 || len(selected) <= max {
		return selected
	}
	return selected[:max]
}

// entryBudget tracks final generator entries across relays, mains, port
// variants and WARP. Synchronous generators report exact leaves via EntryCount;
// deferred encoders (links/base64) only count link-encodable Pushes in pushes,
// and counterless formats count all Pushes.
type entryBudget struct {
	max      int
	counter  interface{ EntryCount() int }
	deferred bool
	pushes   int
}

func (b *entryBudget) used() int {
	if b.counter != nil && !b.deferred {
		return b.counter.EntryCount()
	}
	return b.pushes
}

func (b *entryBudget) left() bool {
	return b.max <= 0 || b.used() < b.max
}

func (b *entryBudget) pushed() {
	b.pushes++
}

// linkEncodable reports whether links/base64 can emit a link for n under cfg.
// Probing with the real links generator keeps budget accounting identical to
// emitLink and Push skip rules without maintaining a second protocol table.
func linkEncodable(n *node.ProxyNode, name string, cfg format.FormatConfig) bool {
	if n == nil {
		return false
	}
	probe := &links.Generator{}
	probe.Push(n, name)
	out, err := probe.Generate(cfg)
	if err != nil {
		// Config-level failures (bad JSON/preference) are not a per-node
		// verdict: pass the node through so the real Generate reports them.
		return !errors.Is(err, links.ErrNoLinksEmitted)
	}
	return len(out) > 0 && probe.EntryCount() > 0
}

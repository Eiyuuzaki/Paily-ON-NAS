package distribution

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

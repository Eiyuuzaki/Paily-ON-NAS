package distribution

import "testing"

func TestCapTotalNodesTrimsTheTailOnly(t *testing.T) {
	mk := func(n int) []SelectedNode {
		out := make([]SelectedNode, n)
		for i := range out {
			out[i].SeqNo = i
		}
		return out
	}
	all := mk(5)
	if got := capTotalNodes(all, 0); len(got) != 5 {
		t.Fatalf("max 0 means no cap, got %d entries", len(got))
	}
	if got := capTotalNodes(all, 9); len(got) != 5 {
		t.Fatalf("a cap above the count must not drop anything, got %d entries", len(got))
	}
	got := capTotalNodes(all, 3)
	if len(got) != 3 || got[0].SeqNo != 0 || got[2].SeqNo != 2 {
		t.Fatalf("want the first three entries in order, got %+v", got)
	}
}

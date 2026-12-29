package cache

import "testing"

func TestSnapshotReadinessSurvivesFailedRefresh(t *testing.T) {
	c := &AliveCache{}
	if c.Ready() {
		t.Fatal("cold cache is ready")
	}
	c.swap(map[string]*tagSubCache{"": {}})
	if !c.Ready() {
		t.Fatal("a successfully built empty snapshot is ready")
	}
	c.status.Failures++
	if !c.Ready() || !c.Status().Stale {
		t.Fatal("a stale snapshot must remain available")
	}
}

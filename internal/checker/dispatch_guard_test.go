package checker

import (
	"context"
	"reflect"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
)

// B1-2: dispatch drops reserved/failed hostnames and reserved literal IPs,
// keeps public endpoints, empty servers (fixtures), and every node sharing
// a kept hostname. The guard is faked; no real DNS.
func TestDispatchableNodes(t *testing.T) {
	nodes := []model.Node{
		{Server: "reserved.example"},
		{Server: "failed.example"},
		{Server: "public.example"},
		{Server: "127.0.0.1"},
		{Server: "8.8.8.8"},
		{Server: ""},
		{Server: "public.example"},
	}
	var gotHosts []string
	kept := dispatchableNodes(context.Background(), nodes, func(_ context.Context, hosts []string) map[string]string {
		gotHosts = append([]string(nil), hosts...)
		return map[string]string{
			"reserved.example": "reserved",
			"failed.example":   "failed",
		}
	})

	if !reflect.DeepEqual(gotHosts, []string{"reserved.example", "failed.example", "public.example"}) {
		t.Fatalf("guard hosts = %v", gotHosts)
	}
	want := []string{"public.example", "8.8.8.8", "", "public.example"}
	if len(kept) != len(want) {
		t.Fatalf("kept %d nodes, want %d", len(kept), len(want))
	}
	for i := range want {
		if kept[i].Server != want[i] {
			t.Errorf("kept[%d].Server = %q, want %q", i, kept[i].Server, want[i])
		}
	}
}

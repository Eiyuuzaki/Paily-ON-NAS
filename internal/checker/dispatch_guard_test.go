package checker

import (
	"context"
	"reflect"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
)

// B1-2: dispatch drops reserved/failed hostnames and reserved literal IPs,
// keeps public endpoints, empty servers (fixtures), and every node sharing
// a kept hostname. Guard-approved hostnames are pinned to a validated IP
// with the name preserved in DispatchHost. Guard and lookup are faked.
func TestDispatchableNodes(t *testing.T) {
	oldLookup := dispatchHostLookup
	dispatchHostLookup = func(_ context.Context, host string) ([]string, error) {
		if host == "public.example" {
			return []string{"93.184.216.34"}, nil
		}
		return nil, context.DeadlineExceeded
	}
	defer func() { dispatchHostLookup = oldLookup }()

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
	want := []string{"93.184.216.34", "8.8.8.8", "", "93.184.216.34"}
	if len(kept) != len(want) {
		t.Fatalf("kept %d nodes, want %d", len(kept), len(want))
	}
	for i := range want {
		if kept[i].Server != want[i] {
			t.Errorf("kept[%d].Server = %q, want %q", i, kept[i].Server, want[i])
		}
	}
	if kept[0].DispatchHost != "public.example" || kept[3].DispatchHost != "public.example" {
		t.Errorf("pinned nodes lost DispatchHost: %q / %q", kept[0].DispatchHost, kept[3].DispatchHost)
	}
	if kept[1].DispatchHost != "" {
		t.Errorf("literal-IP node gained DispatchHost %q", kept[1].DispatchHost)
	}
}

// Pinning re-filters the second resolution: a name that now answers only
// reserved space is dropped, and a lookup failure fails closed.
func TestDispatchableNodesPinRebinding(t *testing.T) {
	oldLookup := dispatchHostLookup
	defer func() { dispatchHostLookup = oldLookup }()
	guardOK := func(_ context.Context, _ []string) map[string]string { return nil }

	dispatchHostLookup = func(_ context.Context, _ string) ([]string, error) {
		return []string{"192.168.1.10"}, nil
	}
	if kept := dispatchableNodes(context.Background(), []model.Node{{Server: "rebind.example"}}, guardOK); len(kept) != 0 {
		t.Fatalf("reserved rebind kept %d nodes", len(kept))
	}

	dispatchHostLookup = func(_ context.Context, _ string) ([]string, error) {
		return []string{"10.0.0.5", "93.184.216.34"}, nil
	}
	kept := dispatchableNodes(context.Background(), []model.Node{{Server: "mixed.example"}}, guardOK)
	if len(kept) != 1 || kept[0].Server != "93.184.216.34" {
		t.Fatalf("mixed answers kept %+v", kept)
	}

	dispatchHostLookup = func(_ context.Context, _ string) ([]string, error) {
		return nil, context.DeadlineExceeded
	}
	if kept := dispatchableNodes(context.Background(), []model.Node{{Server: "down.example"}}, guardOK); len(kept) != 0 {
		t.Fatalf("lookup failure kept %d nodes", len(kept))
	}
}

func TestPinRawServer(t *testing.T) {
	raw := map[string]interface{}{"server": "public.example", "type": "vless"}
	pinRawServer(raw, "93.184.216.34", "public.example")
	if raw["server"] != "93.184.216.34" || raw["servername"] != "public.example" {
		t.Fatalf("pinRawServer = %v", raw)
	}
	raw = map[string]interface{}{"server": "public.example", "sni": "cdn.example"}
	pinRawServer(raw, "93.184.216.34", "public.example")
	if raw["servername"] != "cdn.example" {
		t.Fatalf("existing sni did not fill servername: %v", raw)
	}
	raw = map[string]interface{}{"server": "public.example", "servername": "cdn.example"}
	pinRawServer(raw, "93.184.216.34", "public.example")
	if raw["sni"] != "cdn.example" {
		t.Fatalf("existing servername did not fill sni: %v", raw)
	}
	raw = map[string]interface{}{"server": "8.8.8.8"}
	pinRawServer(raw, "8.8.8.8", "")
	if raw["server"] != "8.8.8.8" {
		t.Fatalf("unpinned node rewritten: %v", raw)
	}
	raw = map[string]interface{}{
		"server":  "public.example",
		"ws-opts": map[string]interface{}{"path": "/ws"},
	}
	pinRawServer(raw, "93.184.216.34", "public.example")
	wsHeaders, _ := raw["ws-opts"].(map[string]interface{})["headers"].(map[string]interface{})
	if wsHeaders["Host"] != "public.example" {
		t.Fatalf("ws Host not pinned to hostname: %v", raw)
	}
	raw = map[string]interface{}{
		"server":    "public.example",
		"http-opts": map[string]interface{}{"headers": map[string]interface{}{"host": "cdn.example"}},
	}
	pinRawServer(raw, "93.184.216.34", "public.example")
	httpHeaders, _ := raw["http-opts"].(map[string]interface{})["headers"].(map[string]interface{})
	if _, ok := httpHeaders["Host"]; ok {
		t.Fatalf("existing Host header overwritten: %v", raw)
	}
	// B4: mihomo v1.19.22 trojan/http/hysteria/hysteria2/tuic/anytls read
	// only sni and fall back to the dialed server — the pinned IP — when it
	// is empty, so a domain node without an explicit SNI needs the hostname
	// backfilled into both fields, and an explicit sni must stay untouched.
	raw = map[string]interface{}{"server": "public.example", "type": "trojan"}
	pinRawServer(raw, "93.184.216.34", "public.example")
	if raw["server"] != "93.184.216.34" || raw["servername"] != "public.example" || raw["sni"] != "public.example" {
		t.Fatalf("trojan domain node lost SNI backfill: %v", raw)
	}
	raw = map[string]interface{}{"server": "public.example", "type": "hysteria2"}
	pinRawServer(raw, "93.184.216.34", "public.example")
	if raw["server"] != "93.184.216.34" || raw["servername"] != "public.example" || raw["sni"] != "public.example" {
		t.Fatalf("hysteria2 domain node lost SNI backfill: %v", raw)
	}
	raw = map[string]interface{}{"server": "public.example", "type": "trojan", "sni": "cdn.example"}
	pinRawServer(raw, "93.184.216.34", "public.example")
	if raw["sni"] != "cdn.example" {
		t.Fatalf("explicit sni overwritten: %v", raw)
	}
}

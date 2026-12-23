package distribution

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
)

// R10-11: a concurrent lookup failure must not overwrite a fresh
// successful verdict and flip the host back to fail-open; a success
// displaces a failure entry.
func TestFamilyFailureDoesNotOverwriteFreshSuccess(t *testing.T) {
	const host = "r10-family.example"
	familyMu.Lock()
	delete(familyCache, host)
	familyMu.Unlock()
	t.Cleanup(func() {
		familyMu.Lock()
		delete(familyCache, host)
		familyMu.Unlock()
	})

	started := time.Now()
	storeFamilyEntry(host, familyEntry{hasV4: false, reserved: true}, started)
	// Failure from a lookup that began before the success stored.
	storeFamilyEntry(host, familyEntry{failed: true}, started.Add(-time.Second))
	ent, err := lookupFamily(context.Background(), host)
	if err != nil {
		t.Fatalf("fresh success was overwritten by failure: %v", err)
	}
	if ent.hasV4 || !ent.reserved {
		t.Fatalf("cached verdict = %+v, want AAAA-only reserved", ent)
	}

	// Success displaces a failure entry even when the failure is newer.
	const host2 = "r10-family2.example"
	familyMu.Lock()
	familyCache[host2] = familyEntry{failed: true, checked: time.Now()}
	familyMu.Unlock()
	t.Cleanup(func() {
		familyMu.Lock()
		delete(familyCache, host2)
		familyMu.Unlock()
	})
	storeFamilyEntry(host2, familyEntry{hasV4: true}, time.Now().Add(-time.Second))
	ent, err = lookupFamily(context.Background(), host2)
	if err != nil || !ent.hasV4 {
		t.Fatalf("success did not displace failure: ent=%+v err=%v", ent, err)
	}
}

// R10-13: backend identity includes both SNI spellings; entries
// sharing servername but differing in sni are different backends.
func TestDedupeKeepsDifferentSNIFieldBackends(t *testing.T) {
	SetSameServerDedup(true)
	t.Cleanup(func() { SetSameServerDedup(true) })
	mk := func(name, sni string, port int) *cache.NodeCacheEntry {
		t.Helper()
		n, err := node.New(map[string]any{
			"name": name, "type": "trojan", "server": "93.184.216.9",
			"port": port, "password": "fixture-password",
			"servername": "shared.example", "sni": sni, "tls": true,
		})
		if err != nil {
			t.Fatalf("node.New: %v", err)
		}
		return &cache.NodeCacheEntry{
			ProxyNode: n, Region: "HK", Server: "93.184.216.9", Protocol: "trojan",
		}
	}
	a := mk("a", "a.example", 443)
	b := mk("b", "b.example", 443)
	if got := dedupeSameServer(currentSelection(), []*cache.NodeCacheEntry{a, b}); len(got) != 2 {
		t.Fatalf("different sni backends collapsed to %d, want 2", len(got))
	}
	a2 := mk("a2", " A.Example ", 8443)
	if got := dedupeSameServer(currentSelection(), []*cache.NodeCacheEntry{a, a2}); len(got) != 1 {
		t.Fatalf("same sni backend (case/space variant) kept %d, want 1", len(got))
	}
}

// R10-14: singbox + warp_enabled + empty selection: the masque WARP
// entry is dropped by singbox, so the response must be 500 (preserve
// the client's last good subscription), not a 200 empty config.
func TestDistributeSingboxWarpOnlyEmptySelectionReturnsError(t *testing.T) {
	resetWARPValidationCache()
	t.Cleanup(resetWARPValidationCache)
	h, _ := newDistributionE2EHandler(t, nil)
	warp := warpConfig{
		Server:     "93.184.216.1",
		Port:       443,
		PrivateKey: "MHcCAQEEIGh1tdfFW7GlS39wCwt0LewgL+YyISHBGmN8Lw1jF++YoAoGCCqGSM49AwEHoUQDQgAEbXicQL0rZGNGp6sjWFpYb1pla1MULLwZJctTu8/qhNr0SFVIPARmA5A7gNzrpxO2VRyQLlM21GqZSr30tbLJKg==",
		PublicKey:  "MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEbXicQL0rZGNGp6sjWFpYb1pla1MULLwZJctTu8/qhNr0SFVIPARmA5A7gNzrpxO2VRyQLlM21GqZSr30tbLJKg==",
		IP:         "93.184.216.2/32",
		Network:    "h3",
		MTU:        1280,
		Name:       "WARP",
	}
	warpJSON, err := json.Marshal(warp)
	if err != nil {
		t.Fatal(err)
	}
	h.cfgValues["warp_enabled"] = "1"
	h.cfgValues["warp_config"] = string(warpJSON)

	w := distributeE2ERequest(h, "singbox")
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, body = %s; want %d", w.Code, w.Body.String(), http.StatusInternalServerError)
	}
}

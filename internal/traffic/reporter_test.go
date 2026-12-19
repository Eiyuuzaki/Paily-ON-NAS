package traffic

import "testing"

// mihomo reports bytes since its own start, so a stored period is the
// difference between two polls, never the counter itself.
func TestPeriodBytes(t *testing.T) {
	cases := []struct {
		name       string
		seen       bool
		last       [2]int64
		upload     int64
		download   int64
		wantUp     int64
		wantDown   int64
		wantPeriod bool
	}{
		{"first sight only sets a baseline", false, [2]int64{}, 500, 900, 0, 0, false},
		{"steady traffic is the difference", true, [2]int64{500, 900}, 1200, 4000, 700, 3100, true},
		{"nothing moved is no period", true, [2]int64{500, 900}, 500, 900, 0, 0, false},
		{"counter went backwards after a mihomo restart", true, [2]int64{5000, 9000}, 20, 30, 0, 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			up, down, ok := periodBytes(c.seen, c.last, mihomoProxy{Upload: c.upload, Download: c.download})
			if ok != c.wantPeriod || up != c.wantUp || down != c.wantDown {
				t.Fatalf("periodBytes = (%d, %d, %v), want (%d, %d, %v)", up, down, ok, c.wantUp, c.wantDown, c.wantPeriod)
			}
		})
	}
}

// Reaudit V7: nodes sharing server:port:type but carrying different
// credentials must not collide in the traffic key.
func TestCredentialFingerprintSeparatesNodes(t *testing.T) {
	keyA := proxyKey("example.test", 443, "vless", credentialFingerprint("uuid-a", "", "", ""))
	keyB := proxyKey("example.test", 443, "vless", credentialFingerprint("uuid-b", "", "", ""))
	if keyA == keyB {
		t.Fatal("nodes with different credentials must have different traffic keys")
	}
	if credentialFingerprint("", "", "", "") != credentialFingerprint("", "", "", "") {
		t.Fatal("credential-less fingerprint must be stable")
	}
}

// Reaudit R1: a vanished proxy's baseline survives one missing poll, then
// expires instead of lingering as a ghost.
func TestAdvanceBaselinesExpiresAbsentKeys(t *testing.T) {
	r := &Reporter{lastCounters: map[string]counterBaseline{
		"key": {counters: [2]int64{10, 20}},
	}}
	r.advanceBaselines(nil)
	baseline, ok := r.lastCounters["key"]
	if !ok || baseline.absent != 1 || baseline.counters != [2]int64{10, 20} {
		t.Fatalf("baseline after one absent poll = (%+v, %v), want retained", baseline, ok)
	}
	r.advanceBaselines(nil)
	if _, ok := r.lastCounters["key"]; ok {
		t.Fatal("baseline must be cleared after two consecutive absent polls")
	}

	// A seen proxy refreshes and resets its absence count.
	r.lastCounters["key"] = counterBaseline{counters: [2]int64{10, 20}, absent: 1}
	r.advanceBaselines(map[string][2]int64{"key": {30, 40}})
	baseline, ok = r.lastCounters["key"]
	if !ok || baseline.absent != 0 || baseline.counters != [2]int64{30, 40} {
		t.Fatalf("baseline after sighting = (%+v, %v), want refreshed", baseline, ok)
	}
}

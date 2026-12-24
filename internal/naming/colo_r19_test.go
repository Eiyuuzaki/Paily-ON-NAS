package naming

import "testing"

func TestEntryColoR19(t *testing.T) {
	coloMu.Lock()
	original := make(map[string]string, len(coloMap))
	for key, value := range coloMap {
		original[key] = value
	}
	coloMap["2605:52c0:2:7297:be24:11ff:feca:a702"] = "HKG"
	coloMap["104.16.0.1"] = "HKG"
	coloMu.Unlock()
	defer func() {
		coloMu.Lock()
		coloMap = original
		coloMu.Unlock()
	}()

	for _, ip := range []string{
		"2605:52C0:0002:7297:BE24:11FF:FECA:A702",
		" ::ffff:104.16.0.1 ",
	} {
		if colo, ok := entryColo(ip); !ok || colo != "HKG" {
			t.Errorf("entryColo(%q) = (%q, %t), want (%q, true)", ip, colo, ok, "HKG")
		}
	}
	if _, ok := entryColo("not-an-ip"); ok {
		t.Error(`entryColo("not-an-ip") returned ok=true, want false`)
	}
}

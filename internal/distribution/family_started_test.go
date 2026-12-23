package distribution

import (
	"testing"
	"time"
)

func TestStoreFamilyEntryLaterStartedWins(t *testing.T) {
	familyMu.Lock()
	oldCache, oldOrder := familyCache, familyOrder
	familyCache = map[string]familyEntry{}
	familyOrder = nil
	familyMu.Unlock()
	defer func() {
		familyMu.Lock()
		familyCache, familyOrder = oldCache, oldOrder
		familyMu.Unlock()
	}()

	base := time.Now()
	storeFamilyEntry("example.test", familyEntry{hasV4: true}, base.Add(-2*time.Second))
	storeFamilyEntry("example.test", familyEntry{reserved: true}, base.Add(-1*time.Second))

	familyMu.Lock()
	got := familyCache["example.test"]
	familyMu.Unlock()
	if !got.reserved {
		t.Fatalf("later-started lookup verdict was discarded: %+v", got)
	}
}

func TestCSVSetNormalization(t *testing.T) {
	regions := csvSetUpper(" hk , tw ")
	if !regions["HK"] || !regions["TW"] {
		t.Fatalf("regions not upper-cased: %v", regions)
	}
	snis := csvSetLower(" Relay.Example.COM ")
	if !snis["relay.example.com"] {
		t.Fatalf("snis not lower-cased: %v", snis)
	}
}

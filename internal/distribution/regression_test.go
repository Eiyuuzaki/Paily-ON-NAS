package distribution

import (
	"context"
	"strings"
	"testing"
)

func TestWorkerAttributionPolicy(t *testing.T) {
	tests := []struct {
		name        string
		server      string
		workerEntry bool
		sni         string
		wantSNI     string
		wantOK      bool
	}{
		{
			name:   "unverified IP is not attributed by SNI",
			server: "93.184.216.10",
			sni:    "worker.example",
		},
		{
			name:    "domain keeps SNI attribution",
			server:  "worker.example",
			sni:     "worker.example",
			wantSNI: "worker.example",
			wantOK:  true,
		},
		{
			name:        "verified Worker IP keeps SNI attribution",
			server:      "93.184.216.11",
			workerEntry: true,
			sni:         "worker.example",
			wantSNI:     "worker.example",
			wantOK:      true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotSNI, gotOK := workerAttributionFor(tt.server, tt.workerEntry, tt.sni)
			if gotSNI != tt.wantSNI || gotOK != tt.wantOK {
				t.Fatalf("workerAttributionFor() = (%q, %t), want (%q, %t)",
					gotSNI, gotOK, tt.wantSNI, tt.wantOK)
			}
		})
	}
}

func TestPublishRenderedSelectionAfterResponseContextGuard(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	called := false
	publishRenderedSelectionAfterResponse(ctx.Err(), func() {
		called = true
	})
	if called {
		t.Fatal("publish callback ran after request context cancellation")
	}

	publishRenderedSelectionAfterResponse(nil, func() {
		called = true
	})
	if !called {
		t.Fatal("publish callback did not run for an active request")
	}
}

func TestUnknownSelfSignedFallbackMatchesNone(t *testing.T) {
	for _, mode := range []string{"", "bogus", "SHORTER", " self-signed "} {
		if got := normalizeSelfSignedFallback(mode); got != "none" {
			t.Fatalf("normalizeSelfSignedFallback(%q) = %q, want none", mode, got)
		}
	}
	if got := normalizeSelfSignedFallback(" SHORT "); got != "short" {
		t.Fatalf("normalizeSelfSignedFallback(%q) = %q, want short", " SHORT ", got)
	}
	if got := normalizeSelfSignedFallback("EMPTY"); got != "empty" {
		t.Fatalf("normalizeSelfSignedFallback(%q) = %q, want empty", "EMPTY", got)
	}
}

func TestSelfSignedTopupDoesNotWrap(t *testing.T) {
	for _, otherMax := range []int{-1, 0} {
		if got := selfSignedTopup("short", otherMax, 0, 0); got != 0 {
			t.Fatalf("short fallback with otherMax=%d produced topup %d", otherMax, got)
		}
		if got := selfSignedTopup("empty", otherMax, 0, 0); got != 0 {
			t.Fatalf("empty fallback with otherMax=%d produced topup %d", otherMax, got)
		}
	}
	if got := selfSignedTopup("short", 2, 2, 0); got != 0 {
		t.Fatalf("short fallback at quota produced topup %d", got)
	}
	if got := selfSignedTopup("short", 3, 2, 0); got != 1 {
		t.Fatalf("short fallback produced topup %d, want 1", got)
	}
}

func TestUnlockFlagsForIsDeterministicAndDeduplicated(t *testing.T) {
	streamingResult := map[string]bool{
		"Netflix": true,
		"netflix": true,
		"YOUTUBE": true,
		"YouTube": true,
	}
	want := "Netflix | YOUTUBE"

	for i := 0; i < 20; i++ {
		got := strings.Join(unlockFlagsFor(streamingResult, []string{
			"NETFLIX", "netflix", "youtube",
		}), " | ")
		if got != want {
			t.Fatalf("unlockFlagsFor() = %q, want %q", got, want)
		}
	}

	got := strings.Join(unlockFlagsFor(streamingResult, nil), " | ")
	if got != want {
		t.Fatalf("unlockFlagsFor() with empty request = %q, want %q", got, want)
	}
}

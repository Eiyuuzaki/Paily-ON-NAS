package handler

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
)

// R11 group C: a corrupt stored raw must come back as null, not as the
// partial map Unmarshal filled before hitting the syntax error.
func TestNodeToDetailCorruptRawReturnsNull(t *testing.T) {
	bad := nodeToDetail(&model.Node{Raw: `{"a":1,`}, nil, nil, nil, nil, nil)
	if bad.Raw == nil {
		t.Fatal("corrupt Raw: detail.Raw is nil pointer, want pointer to nil map")
	}
	if *bad.Raw != nil {
		t.Fatalf("corrupt Raw: *detail.Raw = %#v, want nil", *bad.Raw)
	}

	good := nodeToDetail(&model.Node{Raw: `{"a":1}`}, nil, nil, nil, nil, nil)
	if good.Raw == nil || *good.Raw == nil {
		t.Fatalf("valid Raw: detail.Raw = %#v, want parsed map", good.Raw)
	}
	if v := (*good.Raw)["a"]; v != float64(1) {
		t.Fatalf("valid Raw: a = %#v, want float64(1)", v)
	}
}

// R11 group C: Root's urls must be built from the normalized host, and an
// unset/invalid stored host yields no urls instead of dead https:/// links.
func TestSubURLsNormalizesHostAndRejectsInvalid(t *testing.T) {
	if got := subURLs("", "tok"); got == nil || len(got) != 0 {
		t.Fatalf("subURLs empty host = %#v, want empty non-nil map", got)
	}
	if got := subURLs("asdf", "tok"); got == nil || len(got) != 0 {
		t.Fatalf("subURLs invalid host = %#v, want empty non-nil map", got)
	}

	got := subURLs("HTTPS://Sub.Example.COM/", "t ok")
	if len(got) != 3 {
		t.Fatalf("subURLs valid host returned %d entries (%#v), want 3", len(got), got)
	}
	if want := "https://sub.example.com/clash?token=t+ok"; got["clash"] != want {
		t.Fatalf("subURLs clash = %q, want %q", got["clash"], want)
	}
}

// R11 group C: pasting a full URL with an uppercase scheme is the same URL.
func TestNormalizePublicHostCaseInsensitiveScheme(t *testing.T) {
	for in, want := range map[string]string{
		"HTTPS://sub.example.com/": "sub.example.com",
		"HtTp://Sub.Example.com":   "sub.example.com",
	} {
		got, err := normalizePublicHost(in)
		if err != nil {
			t.Fatalf("normalizePublicHost(%q) error: %v", in, err)
		}
		if got != want {
			t.Fatalf("normalizePublicHost(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestProbePerAddrTimeout(t *testing.T) {
	for _, tc := range []struct {
		remaining time.Duration
		addrs     int
		want      time.Duration
	}{
		{20 * time.Second, 4, 5 * time.Second},
		{9 * time.Second, 3, 3 * time.Second},
		{0, 3, 0},
		{5 * time.Second, 0, 0},
		{-time.Second, 2, 0},
	} {
		if got := probePerAddrTimeout(tc.remaining, tc.addrs); got != tc.want {
			t.Fatalf("probePerAddrTimeout(%v, %d) = %v, want %v", tc.remaining, tc.addrs, got, tc.want)
		}
	}
}

// R11 group C: a black-holed first address gets only its share of the
// budget, so the second address is still tried within the total.
func TestDialProbeAddrsSplitsBudget(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()

	start := time.Now()
	calls := 0
	var firstBudget time.Duration
	var pipeA, pipeB net.Conn
	conn, err := dialProbeAddrs(ctx, "tcp", "443", []string{"192.0.2.1", "192.0.2.2"},
		func(ctx context.Context, network, address string) (net.Conn, error) {
			calls++
			switch calls {
			case 1:
				deadline, ok := ctx.Deadline()
				if !ok {
					return nil, errors.New("missing per-address deadline")
				}
				firstBudget = time.Until(deadline)
				<-ctx.Done()
				return nil, ctx.Err()
			case 2:
				if ctx.Err() != nil {
					return nil, errors.New("second address got an already-expired context")
				}
				pipeA, pipeB = net.Pipe()
				return pipeA, nil
			default:
				return nil, errors.New("unexpected extra dial attempt")
			}
		})
	elapsed := time.Since(start)
	if pipeA != nil {
		_ = pipeA.Close()
	}
	if pipeB != nil {
		_ = pipeB.Close()
	}
	if err != nil {
		t.Fatalf("dialProbeAddrs error: %v", err)
	}
	if conn == nil || calls != 2 {
		t.Fatalf("conn = %v, dial attempts = %d, want conn after 2 attempts", conn, calls)
	}
	if firstBudget <= 100*time.Millisecond || firstBudget >= 300*time.Millisecond {
		t.Fatalf("first per-address budget = %v, want about 200ms (half of 400ms)", firstBudget)
	}
	if elapsed >= 390*time.Millisecond {
		t.Fatalf("dialProbeAddrs elapsed = %v, want <390ms", elapsed)
	}
}

// R11 group C: client.Do returning resp+err (unparsable redirect Location)
// still reports the received status, without leaking the token-bearing URL.
func TestProbeOutcomeReportsStatusOnError(t *testing.T) {
	uerr := &url.Error{
		Op:  "Get",
		URL: "https://sub.example.com/clash?token=secretvalue",
		Err: errors.New("bad location"),
	}
	h := probeOutcome(&http.Response{StatusCode: 302}, uerr, time.Now())
	if code, ok := h["http_code"].(int); !ok || code != 302 {
		t.Fatalf("http_code = %#v, want int(302)", h["http_code"])
	}
	if okVal, _ := h["ok"].(bool); okVal {
		t.Fatal("ok = true, want false on error")
	}
	errText, _ := h["error"].(string)
	if !strings.Contains(errText, "bad location") || strings.Contains(errText, "secretvalue") {
		t.Fatalf("error = %q, want cause only, no token", errText)
	}
	if _, ok := h["latency_ms"].(int64); !ok {
		t.Fatalf("latency_ms = %#v, want int64", h["latency_ms"])
	}

	h = probeOutcome(nil, errors.New("boom"), time.Now())
	if code, ok := h["http_code"].(int); !ok || code != 0 {
		t.Fatalf("nil response http_code = %#v, want int(0)", h["http_code"])
	}
	if okVal, _ := h["ok"].(bool); okVal {
		t.Fatal("nil response ok = true, want false")
	}

	h = probeOutcome(&http.Response{StatusCode: 200}, nil, time.Now())
	if okVal, _ := h["ok"].(bool); !okVal {
		t.Fatal("status 200 ok = false, want true")
	}
	if code, ok := h["http_code"].(int); !ok || code != 200 {
		t.Fatalf("status 200 http_code = %#v, want int(200)", h["http_code"])
	}
	if _, exists := h["error"]; exists {
		t.Fatalf("status 200 unexpectedly has error key: %#v", h["error"])
	}
}

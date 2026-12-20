package handler

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestResolveProbeAddrs(t *testing.T) {
	original := lookupProbeHost
	t.Cleanup(func() { lookupProbeHost = original })

	tests := []struct {
		name      string
		addrs     []string
		lookupErr error
		wantErr   string
	}{
		{"public", []string{"8.8.8.8", "1.1.1.1"}, nil, ""},
		{"lookup failure", nil, errors.New("lookup failed"), "resolution failed"},
		{"empty", nil, nil, "no addresses"},
		{"loopback", []string{"127.0.0.1"}, nil, "reserved address"},
		{"private", []string{"100.64.0.1"}, nil, "reserved address"},
		{"mixed", []string{"8.8.8.8", "100.64.0.1"}, nil, "reserved address"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lookupProbeHost = func(context.Context, string) ([]string, error) {
				return tt.addrs, tt.lookupErr
			}
			got, err := resolveProbeAddrs(context.Background(), "probe.example")
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want %q", err, tt.wantErr)
				}
				if len(got) != 0 {
					t.Fatalf("failed resolution returned addresses: %v", got)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tt.addrs) {
				t.Fatalf("addresses = %v, error = %v, want %v", got, err, tt.addrs)
			}
		})
	}
}

func TestPinnedProbeTransportDialsVerifiedAddresses(t *testing.T) {
	tests := []struct {
		name  string
		addrs []string
	}{
		{"pinned", []string{"127.0.0.1"}},
		{"fallback", []string{"127.0.0.2", "127.0.0.1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			listener, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			_, port, err := net.SplitHostPort(listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			tr := pinnedProbeTransport("probe.example", tt.addrs)
			defer tr.CloseIdleConnections()
			if tr.Proxy != nil || !tr.DisableKeepAlives {
				t.Fatal("probe transport must bypass proxies and disable keep-alives")
			}
			if tr.TLSClientConfig.ServerName != "probe.example" || tr.TLSClientConfig.MinVersion != tls.VersionTLS12 {
				t.Fatalf("unexpected TLS config: %+v", tr.TLSClientConfig)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			conn, err := tr.DialContext(ctx, "tcp", net.JoinHostPort("unrelated.invalid", port))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if got := conn.RemoteAddr().String(); got != listener.Addr().String() {
				t.Fatalf("remote address = %q, want %q", got, listener.Addr().String())
			}
		})
	}
}

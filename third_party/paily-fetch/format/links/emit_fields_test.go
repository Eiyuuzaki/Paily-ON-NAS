package links

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

type fieldsEmitter func(map[string]any, string) (string, bool)

func fieldsNode() map[string]any {
	return map[string]any{
		"server":      "example.com",
		"port":        443,
		"password":    "test-password",
		"uuid":        "00000000-0000-4000-8000-000000000001",
		"private-key": "test-private-key",
		"public-key":  "test-public-key",
	}
}

func fieldsQuery(t *testing.T, emit fieldsEmitter, clash map[string]any) url.Values {
	t.Helper()
	link, ok := emit(clash, "fields")
	if !ok {
		t.Fatal("emission rejected")
	}
	u, err := url.Parse(link)
	if err != nil {
		t.Fatalf("parse link: %v", err)
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		t.Fatalf("parse query: %v", err)
	}
	return q
}

func fieldsWantQuery(t *testing.T, q url.Values, want map[string]string) {
	t.Helper()
	for key, value := range want {
		if got := q.Get(key); got != value {
			t.Errorf("%s = %q, want %q", key, got, value)
		}
	}
}

func fieldsAbsent(t *testing.T, q url.Values, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if _, ok := q[key]; ok {
			t.Errorf("unexpected query parameter %q: %v", key, q[key])
		}
	}
}

func fieldsVMess(t *testing.T, clash map[string]any) map[string]any {
	t.Helper()
	link, ok := emitVMess(clash, "fields", "")
	if !ok {
		t.Fatal("VMess emission rejected")
	}
	if !strings.HasPrefix(link, "vmess://") {
		t.Fatalf("unexpected VMess link: %q", link)
	}
	b, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(link, "vmess://"))
	if err != nil {
		t.Fatalf("decode VMess base64: %v", err)
	}
	var obj map[string]any
	if err := json.Unmarshal(b, &obj); err != nil {
		t.Fatalf("decode VMess JSON: %v", err)
	}
	return obj
}

func fieldsWantVMess(t *testing.T, obj map[string]any, want map[string]string) {
	t.Helper()
	for key, value := range want {
		got, ok := obj[key].(string)
		if !ok || got != value {
			t.Errorf("%s = %#v, want %q", key, obj[key], value)
		}
	}
}

func fieldsSetTLS(clash map[string]any) string {
	config := base64.StdEncoding.EncodeToString([]byte{0, 1, 2, 3})
	clash["alpn"] = []any{"h2", "http/1.1"}
	clash["client-fingerprint"] = "chrome"
	clash["ech-opts"] = map[string]any{
		"enable": true,
		"config": config,
	}
	return config
}

func TestEmitFieldsWireGuard(t *testing.T) {
	for _, tc := range []struct {
		name    string
		allowed any
		dns     any
	}{
		{
			name:    "string",
			allowed: "2001:db8::1/128,2001:db8::1/64",
			dns:     "2001:db8::1,2001:db8::1",
		},
		{
			name:    "strings",
			allowed: []string{"2001:db8::1/128", "2001:db8::1/64"},
			dns:     []string{"2001:db8::1", "2001:db8::1"},
		},
		{
			name:    "any",
			allowed: []any{"2001:db8::1/128", "2001:db8::1/64"},
			dns:     []any{"2001:db8::1", "2001:db8::1"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clash := fieldsNode()
			clash["server"] = "2001:db8::1"
			clash["pre-shared-key"] = "test-psk"
			clash["allowed-ips"] = tc.allowed
			clash["dns"] = tc.dns
			q := fieldsQuery(t, emitWireGuard, clash)
			fieldsWantQuery(t, q, map[string]string{
				"presharedkey": "test-psk",
				"allowedips":   "2001:db8::1/128,2001:db8::1/64",
				"dns":          "2001:db8::1,2001:db8::1",
			})
		})
	}

	clash := fieldsNode()
	q := fieldsQuery(t, emitWireGuard, clash)
	fieldsAbsent(t, q, "presharedkey", "allowedips", "dns")

	clash["pre-shared-key"] = ""
	clash["allowed-ips"] = []string{}
	clash["dns"] = []any{}
	q = fieldsQuery(t, emitWireGuard, clash)
	fieldsAbsent(t, q, "presharedkey", "allowedips", "dns")
}

func TestEmitFieldsVLESSRealityOptions(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts map[string]any
	}{
		{"empty", map[string]any{}},
		{"missing-public-key", map[string]any{"short-id": "0123"}},
	} {
		for _, tlsEnabled := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/tls=%v", tc.name, tlsEnabled), func(t *testing.T) {
				clash := fieldsNode()
				clash["tls"] = tlsEnabled
				clash["reality-opts"] = tc.opts
				if tc.name == "missing-public-key" {
					// R18 B-1: non-empty Reality without a public key is
					// dropped, not degraded to plain TLS.
					if _, ok := emitVLESS(clash, "fields"); ok {
						t.Fatal("expected Reality without public key to be rejected")
					}
					return
				}
				q := fieldsQuery(t, emitVLESS, clash)
				if q.Get("security") == "reality" {
					t.Fatalf("unusable Reality emitted: %v", q)
				}
				if tlsEnabled {
					fieldsWantQuery(t, q, map[string]string{"security": "tls"})
				}
				fieldsAbsent(t, q, "pbk", "sid")
			})
		}
	}
}

func TestEmitFieldsVMessRealityOptions(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts map[string]any
	}{
		{"empty", map[string]any{}},
		{"missing-public-key", map[string]any{"short-id": "0123"}},
	} {
		for _, tlsEnabled := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/tls=%v", tc.name, tlsEnabled), func(t *testing.T) {
				clash := fieldsNode()
				clash["tls"] = tlsEnabled
				clash["reality-opts"] = tc.opts
				if tc.name == "missing-public-key" {
					if _, ok := emitVMess(clash, "fields", ""); ok {
						t.Fatal("expected Reality without public key to be rejected")
					}
					return
				}
				obj := fieldsVMess(t, clash)
				if obj["tls"] == "reality" {
					t.Fatalf("unusable Reality emitted: %#v", obj)
				}
				if tlsEnabled {
					fieldsWantVMess(t, obj, map[string]string{"tls": "tls"})
				} else {
					fieldsWantVMess(t, obj, map[string]string{"tls": ""})
				}
				if _, ok := obj["pbk"]; ok {
					t.Errorf("unexpected pbk: %#v", obj["pbk"])
				}
			})
		}
	}
}

func TestEmitFieldsTLSClients(t *testing.T) {
	hy2 := func(clash map[string]any, name string) (string, bool) {
		return emitHysteria2(clash, name, "")
	}
	for _, tc := range []struct {
		name string
		emit fieldsEmitter
	}{
		{"hy2", hy2},
		{"tuic", emitTUIC},
		{"anytls", emitAnyTLS},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clash := fieldsNode()
			config := fieldsSetTLS(clash)
			clash["fingerprint"] = "test-cert-pin"
			q := fieldsQuery(t, tc.emit, clash)
			fieldsWantQuery(t, q, map[string]string{
				"alpn": "h2,http/1.1",
				"fp":   "chrome",
				"ech":  config,
			})
			if tc.name == "hy2" {
				fieldsWantQuery(t, q, map[string]string{
					"pinSHA256": "test-cert-pin",
				})
			}

			clash["ech-opts"] = map[string]any{
				"enable": false,
				"config": config,
			}
			q = fieldsQuery(t, tc.emit, clash)
			fieldsAbsent(t, q, "ech")

			clash["ech-opts"] = map[string]any{"enable": true}
			q = fieldsQuery(t, tc.emit, clash)
			fieldsAbsent(t, q, "ech")

			q = fieldsQuery(t, tc.emit, fieldsNode())
			fieldsAbsent(t, q, "alpn", "fp", "ech", "pinSHA256")
		})
	}
}

func TestEmitFieldsTUIC(t *testing.T) {
	for _, interval := range []any{"10s", 10, int64(15), float64(2.5)} {
		t.Run(fmt.Sprint(interval), func(t *testing.T) {
			clash := fieldsNode()
			clash["sni"] = "example.com"
			clash["disable-sni"] = true
			clash["reduce-rtt"] = true
			clash["heartbeat-interval"] = interval

			q := fieldsQuery(t, emitTUIC, clash)
			fieldsWantQuery(t, q, map[string]string{
				"disable_sni":        "1",
				"reduce_rtt":         "1",
				"heartbeat_interval": fmt.Sprint(interval),
			})
			fieldsAbsent(t, q, "sni")
		})
	}

	clash := fieldsNode()
	clash["sni"] = "example.com"
	clash["disable-sni"] = false
	clash["reduce-rtt"] = false
	q := fieldsQuery(t, emitTUIC, clash)
	fieldsWantQuery(t, q, map[string]string{"sni": "example.com"})
	fieldsAbsent(t, q, "disable_sni", "reduce_rtt", "heartbeat_interval")
}

func TestEmitFieldsHysteria(t *testing.T) {
	clash := fieldsNode()
	clash["up"] = " 10 Mbps "
	clash["down"] = 20
	clash["auth-str"] = "plain-auth"
	clash["auth"] = base64.StdEncoding.EncodeToString([]byte("fallback"))
	clash["ports"] = "443,8443"
	clash["sni"] = "example.com"
	clash["skip-cert-verify"] = true
	clash["obfs"] = "test-obfs"
	clash["alpn"] = []string{"h3"}
	clash["protocol"] = "faketcp"

	q := fieldsQuery(t, emitHysteria, clash)
	fieldsWantQuery(t, q, map[string]string{
		"auth":      "plain-auth",
		"upmbps":    "10",
		"downmbps":  "20",
		"mport":     "443,8443",
		"peer":      "example.com",
		"insecure":  "1",
		"obfsParam": "test-obfs",
		"alpn":      "h3",
		"protocol":  "faketcp",
	})
	fieldsAbsent(t, q, "auth_str", "ports")

	delete(clash, "auth-str")
	for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding} {
		clash["auth"] = encoding.EncodeToString([]byte("abcde"))
		q = fieldsQuery(t, emitHysteria, clash)
		fieldsWantQuery(t, q, map[string]string{"auth": "abcde"})
		fieldsAbsent(t, q, "auth_str")
	}

	// An auth that cannot be represented as printable text rejects
	// the node (b11e-01); it must not degrade to an unauthenticated link.
	clash["auth"] = ""
	q = fieldsQuery(t, emitHysteria, clash)
	fieldsAbsent(t, q, "auth", "auth_str")
	for _, auth := range []string{
		"not-base64!",
		base64.StdEncoding.EncodeToString([]byte("line\nbreak")),
		base64.StdEncoding.EncodeToString([]byte{0xff}),
	} {
		clash["auth"] = auth
		if _, ok := emitHysteria(clash, "node"); ok {
			t.Fatalf("emitHysteria accepted unrepresentable auth %q", auth)
		}
	}
	delete(clash, "auth")

	clash["protocol"] = "udp"
	q = fieldsQuery(t, emitHysteria, clash)
	fieldsAbsent(t, q, "protocol")
}

func TestEmitFieldsHysteriaRequiresBandwidth(t *testing.T) {
	for _, field := range []string{"up", "down"} {
		for _, value := range []any{nil, "", "   ", " Mbps ", "fast", "NaN", "+Inf"} {
			t.Run(fmt.Sprintf("%s/%v", field, value), func(t *testing.T) {
				clash := fieldsNode()
				clash["up"] = "10"
				clash["down"] = "20"
				if value == nil {
					delete(clash, field)
				} else {
					clash[field] = value
				}
				if link, ok := emitHysteria(clash, "fields"); ok || link != "" {
					t.Fatalf("invalid %s accepted: %q, %v", field, link, ok)
				}
			})
		}
	}
}

func TestEmitFieldsVMessXHTTP(t *testing.T) {
	extra := map[string]any{
		"noGRPCHeader":       true,
		"scMaxEachPostBytes": 1024,
	}
	extraJSON, err := json.Marshal(extra)
	if err != nil {
		t.Fatal(err)
	}

	for _, host := range []any{
		"example.com",
		[]string{"example.com", "2001:db8::1"},
		[]any{"example.com", "2001:db8::1"},
	} {
		t.Run(fmt.Sprintf("%T", host), func(t *testing.T) {
			clash := fieldsNode()
			config := fieldsSetTLS(clash)
			clash["tls"] = true
			clash["servername"] = "example.com"
			clash["skip-cert-verify"] = true
			clash["spider-x"] = "/spider"
			clash["mldsa65-verify"] = "test-pqv"
			clash["cert-sha"] = "test-cert-sha"
			clash["finalmask"] = "test-mask"
			clash["network"] = "xhttp"
			clash["xhttp-opts"] = map[string]any{
				"path":  "/xhttp",
				"host":  host,
				"mode":  "packet-up",
				"extra": extra,
			}

			if _, isList := host.([]string); isList {
				// R18 B-2: differing multi-value host is dropped, not truncated.
				if _, ok := emitVMess(clash, "fields", ""); ok {
					t.Fatal("expected multi-value xhttp host rejection")
				}
				return
			}
			if _, isList := host.([]any); isList {
				if _, ok := emitVMess(clash, "fields", ""); ok {
					t.Fatal("expected multi-value xhttp host rejection")
				}
				return
			}
			obj := fieldsVMess(t, clash)
			fieldsWantVMess(t, obj, map[string]string{
				"net":   "xhttp",
				"path":  "/xhttp",
				"host":  "example.com",
				"mode":  "packet-up",
				"extra": string(extraJSON),
				"tls":   "tls",
				"sni":   "example.com",
				"alpn":  "h2,http/1.1",
				"fp":    "chrome",
				"ech":   config,
				"spx":   "/spider",
				"pqv":   "test-pqv",
				"pcs":   "test-cert-sha",
				"fm":    "test-mask",
			})
			if obj["insecure"] != float64(1) {
				t.Errorf("insecure = %#v, want 1", obj["insecure"])
			}
			value, ok := obj["extra"].(string)
			if !ok || !json.Valid([]byte(value)) {
				t.Errorf("extra is not a JSON string: %#v", obj["extra"])
			}
		})
	}
}

func TestEmitFieldsVMessTransports(t *testing.T) {
	for _, tc := range []struct {
		name    string
		network string
		fields  map[string]any
		want    map[string]string
	}{
		{
			name:    "kcp",
			network: "kcp",
			fields: map[string]any{
				"header-type": "srtp",
				"seed":        "test-seed",
			},
			want: map[string]string{
				"type": "srtp",
				"path": "test-seed",
			},
		},
		{
			name:    "quic",
			network: "quic",
			fields: map[string]any{
				"header-type":   "srtp",
				"quic-security": "none",
				"key":           "test-key",
			},
			want: map[string]string{
				"type": "srtp",
				"host": "none",
				"path": "test-key",
			},
		},
		{
			name:    "tcp",
			network: "tcp",
			fields: map[string]any{
				"http-opts": map[string]any{
					"host": []any{"example.com", "2001:db8::1"},
					"path": []string{"/first", "/second"},
				},
			},
			want: map[string]string{
				"net":  "tcp",
				"type": "http",
				"host": "example.com",
				"path": "/first",
			},
		},
		{
			name: "default-tcp",
			fields: map[string]any{
				"http-opts": map[string]any{
					"host": []string{"example.com"},
					"path": []any{"/first"},
				},
			},
			want: map[string]string{
				"net":  "tcp",
				"type": "http",
				"host": "example.com",
				"path": "/first",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clash := fieldsNode()
			if tc.network != "" {
				clash["network"] = tc.network
			}
			for key, value := range tc.fields {
				clash[key] = value
			}
			if tc.name == "tcp" {
				if _, ok := emitVMess(clash, "fields", ""); ok {
					t.Fatal("expected multi-value http-opts host/path rejection")
				}
				return
			}
			fieldsWantVMess(t, fieldsVMess(t, clash), tc.want)
		})
	}
}

func TestEmitFieldsVLESSXHTTPExtra(t *testing.T) {
	extra := map[string]any{
		"noGRPCHeader":       true,
		"scMaxEachPostBytes": 1024,
	}
	clash := fieldsNode()
	clash["network"] = "xhttp"
	clash["xhttp-opts"] = map[string]any{"extra": extra}

	q := fieldsQuery(t, emitVLESS, clash)
	var got map[string]any
	if err := json.Unmarshal([]byte(q.Get("extra")), &got); err != nil {
		t.Fatalf("decode extra: %v", err)
	}
	if got["noGRPCHeader"] != true || got["scMaxEachPostBytes"] != float64(1024) {
		t.Errorf("unexpected extra: %#v", got)
	}
}

func TestEmitFieldsExtraString(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value any
		want  string
	}{
		{"string", ` {"keep":"spacing"} `, ` {"keep":"spacing"} `},
		{"map", map[string]any{"enabled": true}, `{"enabled":true}`},
		{"typed-map", map[string]string{"mode": "auto"}, `{"mode":"auto"}`},
		{"slice", []any{"a", 2}, `["a",2]`},
		{"typed-slice", []string{"a", "b"}, `["a","b"]`},
		{"number", 12.5, "12.5"},
		{"bool", true, "true"},
		{"nil", nil, ""},
		{"marshal-error", map[string]any{"bad": make(chan int)}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := lExtraString(map[string]any{"extra": tc.value}, "extra")
			if got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
	if got := lExtraString(nil, "extra"); got != "" {
		t.Errorf("missing extra = %q, want empty", got)
	}
}

func TestEmitFieldDropsTCPHTTPOpts(t *testing.T) {
	for _, tc := range []struct {
		name string
		host any
		path any
	}{
		{"strings", "example.com", "/first"},
		{"string slices", []string{"example.com", "2001:db8::1"}, []string{"/first", "/second"}},
		{"any slices", []any{"example.com", "2001:db8::1"}, []any{"/first", "/second"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clash := map[string]any{
				"server":      "example.com",
				"port":        443,
				"uuid":        "id",
				"network":     "tcp",
				"header-type": "none",
				"host":        "2001:db8::1",
				"http-opts":   map[string]any{"host": tc.host, "path": tc.path},
			}
			got, ok := emitVLESS(clash, "node")
			want := "vless://id@example.com:443?encryption=none&headerType=none&host=2001%3Adb8%3A%3A1&type=tcp#node"
			if !ok || got != want {
				t.Fatalf("emitVLESS() = (%q, %v), want (%q, true)", got, ok, want)
			}
		})
	}
}

func TestEmitFieldDropsVMessHTTPUpgrade(t *testing.T) {
	clash := map[string]any{
		"server":  "example.com",
		"port":    443,
		"uuid":    "id",
		"network": "httpupgrade",
	}
	want, ok := emitVMess(clash, "node", "")
	if !ok {
		t.Fatal("emitVMess rejected the explicit httpupgrade transport")
	}
	clash["network"] = "ws"
	clash["ws-opts"] = map[string]any{"v2ray-http-upgrade": true}
	got, ok := emitVMess(clash, "node", "")
	if !ok || got != want {
		t.Fatalf("emitVMess() = (%q, %v), want (%q, true)", got, ok, want)
	}
	clash = map[string]any{
		"server":  "example.com",
		"port":    443,
		"uuid":    "id",
		"network": "httpupgrade",
		"ws-opts": map[string]any{
			"path":    "/upgrade",
			"headers": map[string]any{"Host": "example.com"},
		},
	}
	link, ok := emitVMess(clash, "node", "")
	if !ok {
		t.Fatal("emitVMess rejected httpupgrade with ws-opts")
	}
	payload, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(link, "vmess://"))
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["net"] != "httpupgrade" || decoded["path"] != "/upgrade" || decoded["host"] != "example.com" {
		t.Fatalf("emitVMess(httpupgrade) decoded = %v", decoded)
	}
	bogus := map[string]any{
		"server":  "example.com",
		"port":    443,
		"uuid":    "id",
		"network": "bogus",
	}
	if _, ok := emitVMess(bogus, "node", ""); ok {
		t.Fatal("emitVMess accepted unknown network")
	}
}

func TestEmitFieldDropsHysteria2Bandwidth(t *testing.T) {
	for _, tc := range []struct {
		name             string
		up, down         any
		wantUp, wantDown string
	}{
		{"ints", 100, 200, "100", "200"},
		{"integral floats", float64(100), float64(200), "100", "200"},
		{"fractional floats", 100.5, 200.25, "100.5", "200.25"},
		{"strings", "100 Mbps", "200Mbps", "100", "200"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clash := map[string]any{
				"server":   "example.com",
				"port":     443,
				"password": "pass",
				"up":       tc.up,
				"down":     tc.down,
			}
			got, ok := emitHysteria2(clash, "node", "")
			want := "hy2://pass@example.com:443?down=" + tc.wantDown + "&up=" + tc.wantUp + "#node"
			if !ok || got != want {
				t.Fatalf("emitHysteria2() = (%q, %v), want (%q, true)", got, ok, want)
			}
		})
	}
}

func TestEmitFieldDropsSNIAliases(t *testing.T) {
	for _, tc := range []struct {
		name       string
		emit       func(map[string]any, string) (string, bool)
		key        string
		disableSNI bool
		want       string
	}{
		{"vless", emitVLESS, "sni", false,
			"vless://123e4567-e89b-42d3-a456-426614174000@example.com:443?encryption=none&sni=example.com#node"},
		{"trojan", emitTrojan, "servername", false,
			"trojan://pass@example.com:443?security=tls&sni=example.com#node"},
		{"tuic", emitTUIC, "servername", false,
			"tuic://123e4567-e89b-42d3-a456-426614174000:pass@example.com:443?sni=example.com#node"},
		{"tuic disabled", emitTUIC, "servername", true,
			"tuic://123e4567-e89b-42d3-a456-426614174000:pass@example.com:443?disable_sni=1#node"},
		{"anytls", emitAnyTLS, "servername", false,
			"anytls://pass@example.com:443/?sni=example.com#node"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clash := map[string]any{
				"server":      "example.com",
				"port":        443,
				"uuid":        "123e4567-e89b-42d3-a456-426614174000",
				"password":    "pass",
				tc.key:        "example.com",
				"disable-sni": tc.disableSNI,
			}
			got, ok := tc.emit(clash, "node")
			if !ok || got != tc.want {
				t.Fatalf("emit() = (%q, %v), want (%q, true)", got, ok, tc.want)
			}
		})
	}
}

func TestEmitFieldDropsSNIPrecedence(t *testing.T) {
	clash := map[string]any{
		"servername": "example.com",
		"sni":        "2001:db8::1",
	}
	for _, key := range []string{"servername", "sni"} {
		if got := lSNI(clash, key); got != clash[key] {
			t.Errorf("lSNI(clash, %q) = %q, want %q", key, got, clash[key])
		}
	}
}

func fieldsWantTransport(t *testing.T, clash map[string]any, headerType, host, path string) {
	t.Helper()
	q := fieldsQuery(t, emitVLESS, clash)
	obj := fieldsVMess(t, clash)
	for key, want := range map[string]string{
		"headerType": headerType,
		"host":       host,
		"path":       path,
	} {
		vmessKey := key
		if key == "headerType" {
			vmessKey = "type"
		}
		if want == "" {
			fieldsAbsent(t, q, key)
			if _, ok := obj[vmessKey]; ok {
				t.Errorf("unexpected VMess field %q: %#v", vmessKey, obj[vmessKey])
			}
			continue
		}
		fieldsWantQuery(t, q, map[string]string{key: want})
		fieldsWantVMess(t, obj, map[string]string{vmessKey: want})
	}
}

func TestEmitFieldsTCPHeaderPrecedence(t *testing.T) {
	tests := []struct {
		name                   string
		fields                 map[string]any
		headerType, host, path string
		reject                 bool
	}{
		{
			"options-string",
			map[string]any{"http-opts": map[string]any{"host": "opts.example", "path": "/opts"}},
			"http", "opts.example", "/opts", false,
		},
		{
			"options-strings",
			map[string]any{"http-opts": map[string]any{"host": []string{"opts.example", "second.example"}, "path": []string{"/opts", "/second"}}},
			"", "", "", true,
		},
		{
			"options-any",
			map[string]any{"http-opts": map[string]any{"host": []any{"opts.example", "second.example"}, "path": []any{"/opts", "/second"}}},
			"", "", "", true,
		},
		{
			"top-level-fallback",
			map[string]any{"http-opts": map[string]any{"headers": map[string]any{"User-Agent": ""}}},
			"http", "top.example", "/top", false,
		},
		{
			"empty-options-fallback",
			map[string]any{"http-opts": map[string]any{"headers": map[string]any{"Host": []any{}}, "host": []string{}, "path": []any{}}},
			"http", "top.example", "/top", false,
		},
		{
			"explicit-http-header",
			map[string]any{
				"header-type": "http",
				"http-opts": map[string]any{
					"headers": map[string]any{"Host": []string{"header.example", "second.example"}},
					"host":    "opts.example", "path": "/opts",
				},
			},
			"", "", "", true,
		},
		{
			"explicit-http-without-options",
			map[string]any{"header-type": "http"},
			"http", "top.example", "/top", false,
		},
		{
			"explicit-none",
			map[string]any{
				"header-type": "none",
				"http-opts":   map[string]any{"headers": map[string]any{"Host": []string{"header.example"}}, "host": "opts.example", "path": "/opts"},
			},
			"none", "top.example", "", false,
		},
		{
			"explicit-srtp",
			map[string]any{"header-type": "srtp", "http-opts": map[string]any{"host": "opts.example", "path": "/opts"}},
			"srtp", "top.example", "", false,
		},
		{
			"explicit-none-without-options",
			map[string]any{"header-type": "none"},
			"none", "top.example", "", false,
		},
		{
			"no-header-and-no-options",
			nil,
			"", "top.example", "", false,
		},
		{
			"no-host-and-no-options",
			map[string]any{"host": ""},
			"", "", "", false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			clash := fieldsNode()
			clash["network"] = "tcp"
			clash["host"] = "top.example"
			clash["path"] = "/top"
			for key, value := range tc.fields {
				clash[key] = value
			}
			if tc.reject {
				if _, ok := emitVMess(clash, "fields", ""); ok {
					t.Fatal("expected multi-value rejection")
				}
				return
			}
			fieldsWantTransport(t, clash, tc.headerType, tc.host, tc.path)
		})
	}
}

func TestEmitFieldsHostHeaderShapes(t *testing.T) {
	for _, network := range []string{"tcp", "ws"} {
		for _, key := range []string{"Host", "host", "hOsT"} {
			for _, host := range []any{
				"header.example",
				[]string{"header.example", "second.example"},
				[]any{"header.example", "second.example"},
			} {
				t.Run(fmt.Sprintf("%s/%s/%T", network, key, host), func(t *testing.T) {
					clash := fieldsNode()
					clash["network"] = network
					clash["host"] = "top.example"
					clash["path"] = "/top"
					opts := map[string]any{
						"headers": map[string]any{key: host},
						"host":    "opts.example",
						"path":    "/opts",
					}
					headerType := ""
					if network == "tcp" {
						clash["http-opts"] = opts
						headerType = "http"
					} else {
						clash["ws-opts"] = opts
					}
					if network == "tcp" {
						if _, isList := host.([]string); isList {
							if _, ok := emitVMess(clash, "fields", ""); ok {
								t.Fatal("expected multi-value Host rejection")
							}
							return
						}
						if _, isList := host.([]any); isList {
							if _, ok := emitVMess(clash, "fields", ""); ok {
								t.Fatal("expected multi-value Host rejection")
							}
							return
						}
					}
					if network == "ws" {
						if _, isList := host.([]string); isList {
							if _, ok := emitVLESS(clash, "fields"); ok {
								t.Fatal("expected multi-value Host rejection")
							}
							return
						}
						if _, isList := host.([]any); isList {
							if _, ok := emitVLESS(clash, "fields"); ok {
								t.Fatal("expected multi-value Host rejection")
							}
							return
						}
					}
					fieldsWantTransport(t, clash, headerType, "header.example", "/opts")
				})
			}
		}
	}
}

func TestLHeaderHostDeterministicCaseVariants(t *testing.T) {
	tests := []struct {
		name    string
		headers map[string]any
		want    string
	}{
		{
			name:    "sorted case variants",
			headers: map[string]any{"host": "lower.example", "HOST": "upper.example"},
			want:    "upper.example",
		},
		{
			name:    "canonical spelling wins",
			headers: map[string]any{"Host": "canon.example", "HOST": "upper.example"},
			want:    "canon.example",
		},
		{
			name:    "empty canonical value falls back",
			headers: map[string]any{"Host": "", "host": "lower.example"},
			want:    "lower.example",
		},
		{
			name:    "no host variant",
			headers: map[string]any{"X-Test": "value"},
			want:    "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := lHeaderHost(tt.headers); got != tt.want {
				t.Fatalf("lHeaderHost() = %q, want %q", got, tt.want)
			}
		})
	}
}

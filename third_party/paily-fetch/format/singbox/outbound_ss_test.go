package singbox

import "testing"

func TestSingboxSSMethodAllowlistMatchesSagernetRegistry(t *testing.T) {
	// These are the union of the three MethodList values and "none",
	// verified against sagernet/sing-shadowsocks2 v0.2.2 and the
	// pseudo-version pinned by sing-box v1.14.10.
	accepted := []string{
		"none",
		"aes-128-gcm", "aes-192-gcm", "aes-256-gcm",
		"chacha20-ietf-poly1305", "xchacha20-ietf-poly1305",
		"2022-blake3-aes-128-gcm", "2022-blake3-aes-256-gcm",
		"2022-blake3-chacha20-poly1305",
		"aes-128-ctr", "aes-192-ctr", "aes-256-ctr",
		"aes-128-cfb", "aes-192-cfb", "aes-256-cfb",
		"rc4-md5", "chacha20-ietf", "xchacha20",
	}

	for _, method := range accepted {
		t.Run(method, func(t *testing.T) {
			clash := outboundFixture("ss")
			clash["cipher"] = method
			switch method {
			case "2022-blake3-aes-128-gcm":
				clash["password"] = "AAAAAAAAAAAAAAAAAAAAAA=="
			case "2022-blake3-aes-256-gcm", "2022-blake3-chacha20-poly1305":
				clash["password"] = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
			}

			ob := toSingboxSS(clash, "fixture")
			if ob == nil {
				t.Fatal("toSingboxSS returned nil for an upstream registered method")
			}
			if got := ob["method"]; got != method {
				t.Fatalf("method = %#v, want %q", got, method)
			}
		})
	}

	// These methods exist only in the metacubex registry (or, for
	// camellia-256-cfb, are not registered by the upstream implementation).
	rejected := []string{
		"chacha8-ietf-poly1305",
		"xchacha8-ietf-poly1305",
		"rabbit128-poly1305",
		"aes-128-ccm",
		"aes-192-ccm",
		"aes-256-ccm",
		"aes-128-gcm-siv",
		"aes-256-gcm-siv",
		"aegis-128l",
		"aegis-256",
		"aez-384",
		"deoxys-ii-256-128",
		"lea-128-gcm",
		"lea-192-gcm",
		"lea-256-gcm",
		"ascon128",
		"ascon128a",
		"2022-blake3-chacha8-poly1305",
		"2022-blake3-aes-128-ccm",
		"2022-blake3-aes-256-ccm",
		"chacha20",
		"camellia-256-cfb",
	}

	for _, method := range rejected {
		t.Run(method, func(t *testing.T) {
			clash := outboundFixture("ss")
			clash["cipher"] = method

			if ob := toSingboxSS(clash, "fixture"); ob != nil {
				t.Fatalf("toSingboxSS returned %#v for an unregistered method", ob)
			}
		})
	}
}

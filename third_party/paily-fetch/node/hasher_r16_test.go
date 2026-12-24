package node

import "testing"

func TestHashR16C03DisabledECHConfig(t *testing.T) {
	base := map[string]any{
		"type":   "vless",
		"server": "example.com",
		"port":   443,
	}

	disabled := cloneNodeMap(base)
	disabled["ech-opts"] = map[string]any{"enable": false}

	disabledConfig := cloneNodeMap(base)
	disabledConfig["ech-opts"] = map[string]any{
		"enable": false,
		"config": "AQID",
	}

	disabledOtherConfig := cloneNodeMap(base)
	disabledOtherConfig["ech-opts"] = map[string]any{
		"enable": false,
		"config": "BAUG",
	}

	enabled := cloneNodeMap(base)
	enabled["ech-opts"] = map[string]any{
		"enable": true,
		"config": "AQID",
	}

	if got, want := Hash(disabledConfig), Hash(disabled); got != want {
		t.Fatalf("disabled ECH config changed hash: got %q, want %q", got, want)
	}
	if got, want := Hash(disabledOtherConfig), Hash(disabled); got != want {
		t.Fatalf("disabled ECH config changed hash: got %q, want %q", got, want)
	}
	if got, want := Hash(disabled), Hash(disabledConfig); got != want {
		t.Fatalf("disabled ECH hashes differ: got %q, want %q", got, want)
	}
	if got, want := Hash(enabled), Hash(disabled); got == want {
		t.Fatalf("enabled and disabled ECH hashes match: %q", got)
	}
	if got, want := Hash(disabled), Hash(base); got == want {
		t.Fatalf("disabled ECH and absent ECH hashes match: %q", got)
	}
}

func TestHashR16C04RealityPinsTLS(t *testing.T) {
	base := map[string]any{
		"type":   "vless",
		"server": "example.com",
		"port":   443,
	}

	realityTLSFalse := cloneNodeMap(base)
	realityTLSFalse["security"] = "reality"
	realityTLSFalse["tls"] = false

	reality := cloneNodeMap(base)
	reality["security"] = "reality"

	plainTLSFalse := cloneNodeMap(base)
	plainTLSFalse["tls"] = false

	if got, want := Hash(realityTLSFalse), Hash(reality); got != want {
		t.Fatalf("reality tls:false hash differs: got %q, want %q", got, want)
	}
	if got, want := Hash(realityTLSFalse), Hash(plainTLSFalse); got == want {
		t.Fatalf("reality tls:false and plain tls:false hashes match: %q", got)
	}
}

func TestHashR16C04RealitySuppressesECH(t *testing.T) {
	base := map[string]any{
		"type":   "vless",
		"server": "example.com",
		"port":   443,
		"ech-opts": map[string]any{
			"enable": true,
			"config": "AQID",
		},
	}

	reality := cloneNodeMap(base)
	reality["security"] = "reality"

	for _, security := range []string{"Reality", " reality "} {
		variant := cloneNodeMap(base)
		variant["security"] = security
		if got, want := Hash(variant), Hash(reality); got != want {
			t.Fatalf("security %q was not normalized for ECH suppression: got %q, want %q", security, got, want)
		}
	}
}

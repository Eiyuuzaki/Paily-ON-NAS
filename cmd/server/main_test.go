package main

import (
	"strings"
	"testing"
)

func TestIPScanInUseQueryUsesSafeRawJSON(t *testing.T) {
	if !strings.Contains(ipscanInUseQuery, "paily_safe_jsonb(raw)") {
		t.Error("ipscanInUseQuery must parse raw through paily_safe_jsonb")
	}
	if strings.Contains(ipscanInUseQuery, "raw::jsonb") {
		t.Error("ipscanInUseQuery must not cast raw directly to jsonb")
	}
}

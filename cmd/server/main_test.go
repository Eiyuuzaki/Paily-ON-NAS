package main

import (
	"strings"
	"testing"
)

func TestIPScanInUseQueryUsesSafeRawJSON(t *testing.T) {
	if !strings.Contains(ipscanInUseQuery("postgres"), "paily_safe_jsonb(raw)") {
		t.Error("ipscanInUseQuery must parse raw through paily_safe_jsonb")
	}
	if strings.Contains(ipscanInUseQuery("postgres"), "raw::jsonb") {
		t.Error("ipscanInUseQuery must not cast raw directly to jsonb")
	}
	if sqlite := ipscanInUseQuery("sqlite"); !strings.Contains(sqlite, "json_extract(raw, '$.name')") || strings.Contains(sqlite, "paily_safe_jsonb") {
		t.Errorf("sqlite ipscanInUseQuery must use json_extract, got %q", sqlite)
	}
}

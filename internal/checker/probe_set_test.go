package checker

import (
	"strings"
	"testing"
)

func TestProbeSetQueryUsesSafeMetadataJSON(t *testing.T) {
	if !strings.Contains(probeSetQuery, "jsonb_typeof(paily_safe_jsonb(d.metadata)->'path_ok') = 'boolean'") {
		t.Error("probeSetQuery must check verdict types through paily_safe_jsonb")
	}
	if strings.Contains(probeSetQuery, "metadata::jsonb") {
		t.Error("probeSetQuery must not cast metadata directly to jsonb")
	}
}

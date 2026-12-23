package handler

import (
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
)

func TestDeepCheckToRecordCorruptStreamingResultRemainsNull(t *testing.T) {
	record := deepCheckToRecord(&model.NodeDeepCheck{StreamingResult: `{"stream":`})

	if record.StreamingResult != nil {
		t.Fatalf("streaming result = %#v, want nil", record.StreamingResult)
	}
}

func TestDeepCheckToRecordAbsentStreamingResultUsesEmptyMap(t *testing.T) {
	record := deepCheckToRecord(&model.NodeDeepCheck{})

	if record.StreamingResult == nil {
		t.Fatal("streaming result is nil, want an empty map")
	}
	if len(record.StreamingResult) != 0 {
		t.Fatalf("streaming result = %#v, want empty", record.StreamingResult)
	}
}

func TestDeepCheckToRecordValidStreamingResultRemainsMap(t *testing.T) {
	record := deepCheckToRecord(&model.NodeDeepCheck{StreamingResult: `{"stream":true}`})

	if got := record.StreamingResult["stream"]; !got {
		t.Fatalf("streaming result = %#v, want stream=true", record.StreamingResult)
	}
}

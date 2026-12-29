package distribution

import (
	"errors"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cache"
	"github.com/google/uuid"
)

type selectionPublicationRecorder struct {
	calls  int
	served map[uuid.UUID]struct{}
}

func (r *selectionPublicationRecorder) RecordDistributionSelection(served map[uuid.UUID]struct{}) {
	r.calls++
	r.served = make(map[uuid.UUID]struct{}, len(served))
	for id := range served {
		r.served[id] = struct{}{}
	}
}

func TestRenderedSelectionExcludesSkippedEntries(t *testing.T) {
	good := bucketEntry(t, "secure-HK", "93.184.216.101", false, 0.90)
	good.ID = uuid.MustParse("00000000-0000-0000-0000-000000000001")

	echFailed := *good
	echFailed.ID = uuid.MustParse("00000000-0000-0000-0000-000000000002")

	unrenderable := *good
	unrenderable.ID = uuid.MustParse("00000000-0000-0000-0000-000000000003")
	unrenderable.ProxyNode = nil

	rendered := make(map[uuid.UUID]struct{})
	recordRenderedEntry(rendered, nil, true)
	recordRenderedEntry(rendered, &unrenderable, true)
	recordRenderedEntry(rendered, &echFailed, false)
	recordRenderedEntry(rendered, good, true)
	recordRenderedEntry(rendered, good, true)

	if len(rendered) != 1 {
		t.Fatalf("collected %d IDs, want one successfully pushed entry", len(rendered))
	}
	if _, exists := rendered[good.ID]; !exists {
		t.Fatal("successfully pushed entry missing from rendered set")
	}
}

func TestRecordEmittedNamesCountsOnlyEncodedEntries(t *testing.T) {
	encoded := uuid.MustParse("00000000-0000-0000-0000-000000000021")
	variantOnly := uuid.MustParse("00000000-0000-0000-0000-000000000022")
	unencoded := uuid.MustParse("00000000-0000-0000-0000-000000000023")
	candidates := map[string]uuid.UUID{
		"node-a":      encoded,
		"node-b":      variantOnly,
		"node-b-8443": variantOnly,
		"node-c":      unencoded,
	}
	rendered := make(map[uuid.UUID]struct{})
	recordEmittedNames(rendered, candidates, []string{"node-a", "node-b-8443", "dialer-entry"})
	if len(rendered) != 2 {
		t.Fatalf("recorded %d IDs, want the two encoded entries", len(rendered))
	}
	if _, ok := rendered[encoded]; !ok {
		t.Fatal("encoded primary missing from served set")
	}
	if _, ok := rendered[variantOnly]; !ok {
		t.Fatal("entry served through its port variant missing from served set")
	}
	if _, ok := rendered[unencoded]; ok {
		t.Fatal("pushed-but-unencoded entry counted as served")
	}
}

func TestGenerationFailurePreservesPublishedSelection(t *testing.T) {
	oldID := uuid.MustParse("00000000-0000-0000-0000-000000000011")
	newID := uuid.MustParse("00000000-0000-0000-0000-000000000012")
	recorder := &selectionPublicationRecorder{
		served: map[uuid.UUID]struct{}{oldID: {}},
	}
	rendered := map[uuid.UUID]struct{}{newID: {}}

	publishRenderedSelection(recorder, rendered, 1, errors.New("generate failed"))
	if recorder.calls != 0 {
		t.Fatalf("failed generation published %d times", recorder.calls)
	}
	if _, exists := recorder.served[oldID]; !exists || len(recorder.served) != 1 {
		t.Fatal("failed generation replaced the last good selection")
	}

	publishRenderedSelection(recorder, rendered, 1, nil)
	if recorder.calls != 1 {
		t.Fatalf("successful generation published %d times, want one", recorder.calls)
	}
	if _, exists := recorder.served[newID]; !exists || len(recorder.served) != 1 {
		t.Fatal("successful generation did not publish the rendered selection")
	}
}

func TestPublishRenderedSelectionWithoutCache(t *testing.T) {
	publishRenderedSelection(nil, nil, 0, nil)
}

// Keep the collector's entry type tied to the cache row used by the handler.
var _ = (*cache.NodeCacheEntry)(nil)

// F1-9/L1: an empty rendered set must not wipe the coverage set,
// whatever the selection size.
func TestPublishRenderedSelectionEmptyRenderedKeepsPrevious(t *testing.T) {
	oldID := uuid.MustParse("00000000-0000-0000-0000-000000000031")
	recorder := &selectionPublicationRecorder{served: map[uuid.UUID]struct{}{oldID: {}}}
	publishRenderedSelection(recorder, map[uuid.UUID]struct{}{}, 3, nil)
	if recorder.calls != 0 {
		t.Fatalf("empty rendered set published %d times", recorder.calls)
	}
	if _, exists := recorder.served[oldID]; !exists || len(recorder.served) != 1 {
		t.Fatal("empty rendered set replaced the last good selection")
	}
}

func TestPublishRenderedSelectionEmptySelectionKeepsPrevious(t *testing.T) {
	oldID := uuid.MustParse("00000000-0000-0000-0000-000000000032")
	recorder := &selectionPublicationRecorder{served: map[uuid.UUID]struct{}{oldID: {}}}
	publishRenderedSelection(recorder, map[uuid.UUID]struct{}{}, 0, nil)
	if recorder.calls != 0 {
		t.Fatalf("empty selection published %d times, want none", recorder.calls)
	}
	if _, exists := recorder.served[oldID]; !exists || len(recorder.served) != 1 {
		t.Fatal("empty selection wiped the previous coverage set")
	}
}

type fakeEntryCounter struct {
	n int
}

func (c fakeEntryCounter) EntryCount() int {
	return c.n
}

func TestCounterAccepted(t *testing.T) {
	tests := []struct {
		name    string
		counter interface{ EntryCount() int }
		before  int
		want    bool
	}{
		{
			name:    "nil counter",
			counter: nil,
			before:  0,
			want:    false,
		},
		{
			name:    "no increase",
			counter: fakeEntryCounter{n: 3},
			before:  3,
			want:    false,
		},
		{
			name:    "increase",
			counter: fakeEntryCounter{n: 4},
			before:  3,
			want:    true,
		},
		{
			name:    "zero count",
			counter: fakeEntryCounter{n: 0},
			before:  0,
			want:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := counterAccepted(tt.counter, tt.before); got != tt.want {
				t.Errorf("counterAccepted(%v, %d) = %t, want %t", tt.counter, tt.before, got, tt.want)
			}
		})
	}
}

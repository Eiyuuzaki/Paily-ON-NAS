package source

import (
	"reflect"
	"testing"

	"github.com/google/uuid"
)

func TestChunkUUIDs(t *testing.T) {
	if got := chunkUUIDs(nil, 2); got != nil {
		t.Fatalf("chunkUUIDs(nil, 2) = %#v, want nil", got)
	}

	ids := []uuid.UUID{
		uuid.MustParse("11111111-1111-1111-1111-111111111111"),
		uuid.MustParse("22222222-2222-2222-2222-222222222222"),
		uuid.MustParse("33333333-3333-3333-3333-333333333333"),
		uuid.MustParse("44444444-4444-4444-4444-444444444444"),
		uuid.MustParse("55555555-5555-5555-5555-555555555555"),
	}

	got := chunkUUIDs(ids, 2)
	want := [][]uuid.UUID{ids[:2], ids[2:4], ids[4:]}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("chunkUUIDs(ids, 2) = %#v, want %#v", got, want)
	}

	for _, batchSize := range []int{0, -1, len(ids), len(ids) + 1} {
		got = chunkUUIDs(ids, batchSize)
		if len(got) != 1 || !reflect.DeepEqual(got[0], ids) {
			t.Fatalf("chunkUUIDs(ids, %d) = %#v, want one full batch", batchSize, got)
		}
	}
}

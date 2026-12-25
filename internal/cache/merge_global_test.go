package cache

import (
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/google/uuid"
)

func deepEntry(id uuid.UUID, region string, score float64, streaming map[string]bool, speed int) *NodeCacheEntry {
	return &NodeCacheEntry{ID: id, Region: region, Score: score, StreamingResult: streaming, SpeedKbps: speed}
}

// The global view merges every tag's copy of a node, and tagSet always carries
// "default", which normally has no deep rows. Picking a copy by map iteration
// order made a node's unlock flags flip between rebuilds, so nodes appeared and
// vanished from filter_unlock subscriptions. Repeat the merge many times: a
// single run cannot catch an order dependency.
func TestMergeGlobalPrefersDeepEvidence(t *testing.T) {
	id := uuid.New()
	empty := deepEntry(id, "HK", 0.10, nil, 0)
	withDeep := deepEntry(id, "HK", 0.90, map[string]bool{"netflix": true}, 1200)
	tags := map[string]struct{}{"default": {}, "local": {}}
	nodeByID := map[uuid.UUID]*model.Node{id: {ID: id, Score: 0.55}}

	for i := 0; i < 50; i++ {
		newTags := map[string]*tagSubCache{
			"default": {entries: map[uuid.UUID]*NodeCacheEntry{id: empty}},
			"local":   {entries: map[uuid.UUID]*NodeCacheEntry{id: withDeep}},
		}
		got := mergeGlobal(newTags, tags, nodeByID).entries[id]
		if got == nil {
			t.Fatal("node missing from the global view")
		}
		if !got.StreamingResult["netflix"] {
			t.Fatalf("run %d: unlock flags lost, merge is order-dependent", i)
		}
		if got.Score != 0.55 {
			t.Fatalf("run %d: score must come from nodes.score, got %v", i, got.Score)
		}
	}
}

// Two copies with deep evidence resolve by tag name, so the result is stable.
func TestMergeGlobalTieBreaksByTagName(t *testing.T) {
	id := uuid.New()
	a := deepEntry(id, "HK", 0.1, map[string]bool{"a": true}, 100)
	b := deepEntry(id, "HK", 0.2, map[string]bool{"b": true}, 200)
	tags := map[string]struct{}{"alpha": {}, "zeta": {}}
	for i := 0; i < 30; i++ {
		newTags := map[string]*tagSubCache{
			"alpha": {entries: map[uuid.UUID]*NodeCacheEntry{id: a}},
			"zeta":  {entries: map[uuid.UUID]*NodeCacheEntry{id: b}},
		}
		got := mergeGlobal(newTags, tags, nil).entries[id]
		if !got.StreamingResult["a"] || got.StreamingResult["b"] {
			t.Fatalf("run %d: expected the alphabetically first tag to win", i)
		}
	}
}

func TestMergeGlobalNewerEvidenceWins(t *testing.T) {
	id := uuid.New()
	t1 := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)
	alphaFailed := deepEntry(id, "HK", 0.1, nil, 0)
	alphaFailed.PathChecked = true
	alphaFailed.EvidenceCheckedAt = t1
	alphaFailed.PathCheckedAt = t1
	zetaPassed := deepEntry(id, "HK", 0.2, map[string]bool{"netflix": true}, 0)
	zetaPassed.PathChecked = true
	zetaPassed.PathVerified = true
	zetaPassed.EvidenceCheckedAt = t2
	zetaPassed.PathCheckedAt = t2
	tags := map[string]struct{}{"alpha": {}, "zeta": {}}
	merge := func(alpha, zeta *NodeCacheEntry) *NodeCacheEntry {
		return mergeGlobal(map[string]*tagSubCache{
			"alpha": {entries: map[uuid.UUID]*NodeCacheEntry{id: alpha}},
			"zeta":  {entries: map[uuid.UUID]*NodeCacheEntry{id: zeta}},
		}, tags, nil).entries[id]
	}

	got := merge(alphaFailed, zetaPassed)
	if !got.PathVerified || !got.StreamingResult["netflix"] {
		t.Fatalf("newer recovered evidence did not win: %+v", got)
	}

	alphaFailed.EvidenceCheckedAt = t2
	alphaFailed.PathCheckedAt = t2
	zetaPassed.EvidenceCheckedAt = t1
	zetaPassed.PathCheckedAt = t1
	got = merge(alphaFailed, zetaPassed)
	if got.PathVerified || !got.PathChecked {
		t.Fatalf("newer path failure did not win: %+v", got)
	}

	alphaFailed.EvidenceCheckedAt = t1
	alphaFailed.PathCheckedAt = t1
	zetaPassed.EvidenceCheckedAt = t1
	zetaPassed.PathCheckedAt = t1
	got = merge(alphaFailed, zetaPassed)
	if got.PathVerified {
		t.Fatalf("equal timestamps should keep alphabetically first tag: %+v", got)
	}

	evidenceLess := deepEntry(id, "HK", 0.3, nil, 0)
	evidenceLess.EvidenceCheckedAt = t2.Add(time.Hour)
	got = merge(alphaFailed, evidenceLess)
	if !got.PathChecked {
		t.Fatalf("newer evidence-less copy replaced deep evidence: %+v", got)
	}
}

// An empty region keeps landing in its own bucket, as before.
func TestMergeGlobalBucketsUnknownRegion(t *testing.T) {
	id := uuid.New()
	e := deepEntry(id, "", 0.5, nil, 0)
	tags := map[string]struct{}{"local": {}}
	newTags := map[string]*tagSubCache{"local": {entries: map[uuid.UUID]*NodeCacheEntry{id: e}}}
	got := mergeGlobal(newTags, tags, nil)
	if len(got.byRegion["unknown"]) != 1 {
		t.Fatalf("empty region must bucket as unknown, got buckets %v", len(got.byRegion))
	}
}

// Audit C1: a path verdict alone is deep evidence — the global view must keep
// the copy carrying path_ok=false instead of the never-checked one.
func TestMergeGlobalKeepsPathVerdict(t *testing.T) {
	id := uuid.New()
	empty := deepEntry(id, "HK", 0.5, nil, 0)
	pathFailed := deepEntry(id, "HK", 0.5, nil, 0)
	pathFailed.PathChecked = true
	pathFailed.PathVerified = false
	newTags := map[string]*tagSubCache{
		"default": {entries: map[uuid.UUID]*NodeCacheEntry{id: empty}},
		"local":   {entries: map[uuid.UUID]*NodeCacheEntry{id: pathFailed}},
	}
	tagSet := map[string]struct{}{"default": {}, "local": {}}
	global := mergeGlobal(newTags, tagSet, nil)
	got := global.entries[id]
	if got == nil || !got.PathChecked || got.PathVerified {
		t.Fatalf("global view lost the path failure verdict: %+v", got)
	}
	// The global copy must not alias the per-tag entry's streaming map.
	if got.StreamingResult != nil {
		got.StreamingResult["x"] = true
		if pathFailed.StreamingResult["x"] {
			t.Fatal("global copy aliases the per-tag streaming map")
		}
	}
}

// F1-13: evidence fields merge per-field — the winning copy keeps its
// fields and the loser fills the gaps, in both directions.
func TestMergeGlobalFillsEvidenceGaps(t *testing.T) {
	id := uuid.New()
	t1 := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)
	tags := map[string]struct{}{"alpha": {}, "zeta": {}}
	nodeByID := map[uuid.UUID]*model.Node{id: {ID: id, Score: 0.55}}
	merge := func(alpha, zeta *NodeCacheEntry) *NodeCacheEntry {
		return mergeGlobal(map[string]*tagSubCache{
			"alpha": {entries: map[uuid.UUID]*NodeCacheEntry{id: alpha}},
			"zeta":  {entries: map[uuid.UUID]*NodeCacheEntry{id: zeta}},
		}, tags, nodeByID).entries[id]
	}

	// Alpha newer with streaming only; zeta older with speed + path.
	alpha := deepEntry(id, "HK", 0.1, map[string]bool{"netflix": true}, 0)
	alpha.EvidenceCheckedAt = t2
	zeta := deepEntry(id, "HK", 0.2, nil, 900)
	zeta.PathChecked = true
	zeta.PathVerified = true
	zeta.EvidenceCheckedAt = t1
	got := merge(alpha, zeta)
	if !got.StreamingResult["netflix"] || got.SpeedKbps != 900 || !got.PathChecked || !got.PathVerified {
		t.Fatalf("loser evidence not filled: %+v", got)
	}
	if got.Score != 0.55 {
		t.Fatalf("score must come from nodes.score, got %v", got.Score)
	}
	if !got.EvidenceCheckedAt.Equal(t2) {
		t.Fatalf("evidence time must be the winner's, got %v", got.EvidenceCheckedAt)
	}
	// The merged streaming map must not alias the per-tag map.
	got.StreamingResult["netflix"] = false
	if !alpha.StreamingResult["netflix"] {
		t.Fatal("merged streaming map aliases the per-tag entry")
	}

	// Reverse: alpha newer with speed only; zeta older with streaming.
	alpha2 := deepEntry(id, "HK", 0.3, nil, 700)
	alpha2.EvidenceCheckedAt = t2
	zeta2 := deepEntry(id, "HK", 0.4, map[string]bool{"netflix": true}, 0)
	zeta2.EvidenceCheckedAt = t1
	got = merge(alpha2, zeta2)
	if got.SpeedKbps != 700 || !got.StreamingResult["netflix"] {
		t.Fatalf("reverse gap fill failed: %+v", got)
	}
	got.StreamingResult["netflix"] = false
	if !zeta2.StreamingResult["netflix"] {
		t.Fatal("filled streaming map aliases the loser entry")
	}
}

func TestMergeGlobalEvidenceByField(t *testing.T) {
	id := uuid.New()
	merge := func(t *testing.T, rows map[string]*NodeCacheEntry) *NodeCacheEntry {
		t.Helper()
		tags := make(map[string]*tagSubCache, len(rows))
		set := make(map[string]struct{}, len(rows))
		for tag, row := range rows {
			tags[tag] = &tagSubCache{entries: map[uuid.UUID]*NodeCacheEntry{id: row}}
			set[tag] = struct{}{}
		}
		got := mergeGlobal(tags, set, nil).entries[id]
		if got == nil {
			t.Fatal("missing global entry")
		}
		return got
	}

	oldest := time.Unix(100, 0)
	middle := oldest.Add(time.Minute)
	latest := middle.Add(time.Minute)
	for _, tc := range []struct {
		name            string
		betaOK, gammaOK bool
		gammaAt         time.Time
		wantOK          bool
	}{
		{"newer failure", true, false, middle, false},
		{"newer recovery", false, true, middle, true},
		{"equal times favor beta", false, true, oldest, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := merge(t, map[string]*NodeCacheEntry{
				"alpha": {SpeedKbps: 900, SpeedCheckedAt: latest, EvidenceCheckedAt: latest},
				"beta":  {PathChecked: true, PathVerified: tc.betaOK, EvidenceCheckedAt: oldest, PathCheckedAt: oldest},
				"gamma": {PathChecked: true, PathVerified: tc.gammaOK, EvidenceCheckedAt: tc.gammaAt, PathCheckedAt: tc.gammaAt},
			})
			if !got.PathChecked || got.PathVerified != tc.wantOK {
				t.Fatalf("path checked=%t verified=%t, want checked=true verified=%t",
					got.PathChecked, got.PathVerified, tc.wantOK)
			}
			if got.SpeedKbps != 900 || !got.EvidenceCheckedAt.Equal(latest) {
				t.Fatalf("speed=%d checked_at=%v, want 900 at %v", got.SpeedKbps, got.EvidenceCheckedAt, latest)
			}
		})
	}

	t.Run("speed and streaming from different tags", func(t *testing.T) {
		streaming := map[string]bool{"netflix": false}
		got := merge(t, map[string]*NodeCacheEntry{
			"alpha": {PathChecked: true, PathVerified: true, EvidenceCheckedAt: latest, PathCheckedAt: latest},
			"beta": {
				SpeedKbps:         900,
				SpeedCheckedAt:    oldest,
				StreamingResult:   map[string]bool{"netflix": true, "old": true},
				EvidenceCheckedAt: oldest,
			},
			"delta":   {StreamingResult: streaming, EvidenceCheckedAt: middle},
			"epsilon": {EvidenceCheckedAt: latest.Add(time.Minute)},
			"gamma":   {SpeedKbps: 300, SpeedCheckedAt: middle, EvidenceCheckedAt: middle},
			"omega":   {SpeedKbps: 500, SpeedCheckedAt: middle, StreamingResult: map[string]bool{"netflix": true}, EvidenceCheckedAt: middle},
		})
		if got.SpeedKbps != 300 || !got.EvidenceCheckedAt.Equal(latest) {
			t.Fatalf("speed=%d checked_at=%v, want 300 at %v", got.SpeedKbps, got.EvidenceCheckedAt, latest)
		}
		if ok, found := got.StreamingResult["netflix"]; !found || ok || len(got.StreamingResult) != 1 {
			t.Fatalf("streaming=%v, want %v", got.StreamingResult, streaming)
		}
		got.StreamingResult["netflix"] = true
		if streaming["netflix"] {
			t.Fatal("global streaming map aliases delta")
		}
	})

	t.Run("no evidence", func(t *testing.T) {
		got := merge(t, map[string]*NodeCacheEntry{
			"alpha": {EvidenceCheckedAt: latest},
			"beta":  {EvidenceCheckedAt: oldest},
			"gamma": {EvidenceCheckedAt: middle},
		})
		if got.PathChecked || !got.EvidenceCheckedAt.IsZero() {
			t.Fatalf("missing evidence reported as checked: %+v", got)
		}
	})
}

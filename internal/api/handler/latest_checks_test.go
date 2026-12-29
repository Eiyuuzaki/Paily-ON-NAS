package handler

import (
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtime"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/pgtest"
	"github.com/Eiyuuzaki/paily-on-nas/internal/node"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func TestLatestChecksSQLite(t *testing.T) {
	db := openR12SQLite(t)
	if err := db.AutoMigrate(&model.Node{}, &model.NodeInitialCheck{}, &model.NodeDeepCheck{}); err != nil {
		t.Fatal(err)
	}
	checkLatestRows(t, db)
}

func TestLatestChecksPostgres(t *testing.T) {
	checkLatestRows(t, pgtest.Open(t))
}

func checkLatestRows(t *testing.T, db *gorm.DB) {
	t.Helper()
	a, b, missing := uuid.New(), uuid.New(), uuid.New()
	if err := db.Create(&model.Node{ID: a, Hash: a.String(), Server: "fixture.example", Protocol: "http", Alive: true}).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond).Add(20 * time.Microsecond)
	var initial []model.NodeInitialCheck
	var deep []model.NodeDeepCheck
	// The first two rows tie. The last row has a larger ID but an older
	// timestamp. A separate node has only one check, another has none.
	for i, id := range []uuid.UUID{a, a, b, a} {
		at := now
		switch i {
		case 1:
			at = now.In(time.FixedZone("west", -10*3600))
		case 3:
			at = now.Add(-time.Microsecond).In(time.FixedZone("east", 8*3600))
		}
		initial = append(initial, model.NodeInitialCheck{NodeID: id, CheckedAt: at, LatencyMs: 10 + i})
		deep = append(deep, model.NodeDeepCheck{NodeID: id, Source: "direct", CheckedAt: at, AvgLatencyMs: 20 + i})
	}
	deep[1].StreamingResult = `{"sample":true}`
	deep[1].Metadata = `{"path_key":"current","path_ok":true}`
	deep[3].Metadata = `{"path_key":"earlier","path_ok":false}`
	if err := db.Create(&initial).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&deep).Error; err != nil {
		t.Fatal(err)
	}
	ids := []uuid.UUID{b, a, missing, a}
	got, err := latestInitialChecksBatch(t.Context(), db, ids)
	if err != nil || len(got) != 2 || got[a] == nil || got[b] == nil || got[a].ID != initial[1].ID || got[b].ID != initial[2].ID || got[a].LatencyMs != 11 {
		t.Fatalf("wrong latest initial checks: %v", err)
	}
	scans, err := latestDeepChecksBatch(t.Context(), db, ids)
	if err != nil || len(scans) != 2 || scans[a] == nil || scans[b] == nil || scans[a].ID != deep[1].ID || scans[b].ID != deep[2].ID || scans[a].AvgLatencyMs != 21 {
		t.Fatalf("wrong latest deep checks: %v", err)
	}
	// The detail, history and filtered views must pick the same rows as
	// the summaries, including when a later local time is an older instant.
	svc := node.NewService(db)
	first, _, err := svc.GetInitialChecks(t.Context(), a, 1, 1, nil)
	if err != nil || len(first) != 1 || first[0].ID != got[a].ID {
		t.Errorf("initial history disagrees with list: %v", err)
	}
	history, _, err := svc.GetDeepChecks(t.Context(), a, 1, 1, nil)
	if err != nil || len(history) != 1 || history[0].ID != scans[a].ID {
		t.Errorf("deep history disagrees with list: %v", err)
	}
	detail, err := svc.GetLatestDeepCheck(t.Context(), a)
	if err != nil || detail == nil || detail.ID != scans[a].ID {
		t.Errorf("deep detail disagrees with list: %v", err)
	}
	filtered, total, err := svc.List(t.Context(), node.NodeListFilter{HasStreaming: []string{"sample"}, Limit: 10})
	if err != nil || total != 1 || len(filtered) != 1 || filtered[0].ID != a {
		t.Errorf("streaming filter disagrees with list: %v", err)
	}
	streams, _, latencies, err := loadNodeMaps(t.Context(), db, []uuid.UUID{a}, "Latency > 0 && Streaming.sample")
	if err != nil || streams[a.String()] != deep[1].StreamingResult || latencies[a.String()] != initial[1].LatencyMs {
		t.Errorf("search disagrees with list: %v", err)
	}
	common := []string{"HK"}
	dialect := db.Dialector.Name()
	cutoff := dbtime.Value(db, now.Add(-24*time.Hour))
	var verdict struct{ Passed int64 }
	args := pathCoverageArgs(common, 0, 70, true, cutoff, dbtime.Value(db, now.Add(-7*24*time.Hour)))
	if err := db.Raw(pathCoverageQuery(common, dialect), args...).Scan(&verdict).Error; err != nil || verdict.Passed != 1 {
		t.Errorf("coverage disagrees with list: %v", err)
	}
	var paths []pathQualityObservation
	if err := db.Raw(pathQualityQuery(dialect), cutoff, cutoff, cutoff, cutoff).Scan(&paths).Error; err != nil || len(paths) != 1 || paths[0].PathKey != "current" {
		t.Errorf("path quality disagrees with list: %v", err)
	}
}

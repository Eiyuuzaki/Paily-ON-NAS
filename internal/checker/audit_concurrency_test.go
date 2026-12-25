package checker

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestAliveVotesLockAllCandidatesBeforeReadingVotes(t *testing.T) {
	idA, idB := uuid.New(), uuid.New()
	ids := []string{idA.String(), idB.String()}
	slices.Sort(ids)
	db := dbtest.Open(t,
		dbtest.Step{
			SQL:     "FOR UPDATE",
			Args:    dbtest.Row{ids[0], ids[1]},
			Columns: "id",
			Rows:    []dbtest.Row{{ids[0]}, {ids[1]}},
		},
		dbtest.Step{
			SQL:     "FROM node_initial_checks",
			Columns: "node_id ok_count bad_count",
			Rows:    []dbtest.Row{{idA.String(), int64(1), int64(0)}},
		},
		dbtest.Step{SQL: "UPDATE", Write: true},
	)
	dead, err := (&Handler{db: db}).batchAliveDecision(context.Background(), []uuid.UUID{idB, idA}, uuid.New(), 60, 24)
	if err != nil || len(dead) != 0 {
		t.Fatalf("dead, err = %v, %v", dead, err)
	}
}

func openGeoIPSQLite(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open("file:"+uuid.NewString()+"?mode=memory&cache=shared"), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Node{}); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestEnrichRegionGeoIPDeduplicatesHostnamesAndSharesResult(t *testing.T) {
	db := openGeoIPSQLite(t)
	ids := make([]uuid.UUID, 20)
	for i := range ids {
		ids[i] = uuid.New()
		host := "Shared-Node.Example.Invalid"
		if i%2 == 0 {
			host = "shared-node.example.invalid"
		}
		n := model.Node{ID: ids[i], Hash: fmt.Sprintf("h-%s", ids[i]), Server: host, Protocol: "http", Raw: "{}", Alive: true}
		if err := db.Create(&n).Error; err != nil {
			t.Fatal(err)
		}
	}
	var lookups atomic.Int32
	origLookup := geoIPLookupHost
	geoIPLookupHost = func(_ context.Context, host string) ([]string, error) {
		lookups.Add(1)
		if host != "shared-node.example.invalid" {
			return nil, fmt.Errorf("unexpected host")
		}
		return []string{"8.8.8.8"}, nil
	}
	t.Cleanup(func() { geoIPLookupHost = origLookup })
	useGeoIPTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"ip":%q,"location":{"country_code":"US"}}`, r.URL.Path[1:])
	})

	regions, sources := map[uuid.UUID]string{}, map[uuid.UUID]string{}
	enrichRegionGeoIP(context.Background(), db, ids, regions, sources)
	if got := lookups.Load(); got != 1 {
		t.Fatalf("hostname lookups = %d, want 1", got)
	}
	if len(regions) != len(ids) {
		t.Fatalf("resolved regions = %d, want %d", len(regions), len(ids))
	}
}

func TestEnrichRegionGeoIPRespectsTotalBudgetWithSlowDNS(t *testing.T) {
	db := openGeoIPSQLite(t)
	ids := make([]uuid.UUID, 200)
	for i := range ids {
		ids[i] = uuid.New()
		n := model.Node{ID: ids[i], Hash: fmt.Sprintf("h-%s", ids[i]), Server: fmt.Sprintf("slow-%d.example.invalid", i), Protocol: "http", Raw: "{}", Alive: true}
		if err := db.Create(&n).Error; err != nil {
			t.Fatal(err)
		}
	}
	origBudget, origLookup := geoIPLookupTimeout, geoIPLookupHost
	geoIPLookupTimeout = 120 * time.Millisecond
	var attempts atomic.Int32
	geoIPLookupHost = func(ctx context.Context, _ string) ([]string, error) {
		attempts.Add(1)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	t.Cleanup(func() {
		geoIPLookupTimeout = origBudget
		geoIPLookupHost = origLookup
	})

	start := time.Now()
	enrichRegionGeoIP(context.Background(), db, ids, map[uuid.UUID]string{}, map[uuid.UUID]string{})
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("enrichment took %s, want < 1s with 120ms budget", elapsed)
	}
	if got := attempts.Load(); got == 0 || got >= int32(len(ids)) {
		t.Fatalf("DNS attempts = %d, want bounded in (0, %d)", got, len(ids))
	}
}

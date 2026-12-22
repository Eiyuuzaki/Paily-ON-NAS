package handler

import (
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestCFQuotaCacheUpsertFetchedAt(t *testing.T) {
	tests := []struct {
		name       string
		oldValue   string
		newFetched string
		wantTotal  int
	}{
		{
			name:       "older fetched_at replaces newer cached value",
			oldValue:   `{"total":2,"fetched_at":"2024-01-02T00:00:00Z"}`,
			newFetched: "2024-01-01T00:00:00Z",
			wantTotal:  2,
		},
		{
			name:       "newer fetched_at replaces older cached value",
			oldValue:   `{"total":1,"fetched_at":"2024-01-01T00:00:00Z"}`,
			newFetched: "2024-01-02T00:00:00Z",
			wantTotal:  2,
		},
		{
			name:       "missing fetched_at is treated as oldest",
			oldValue:   `{"total":1}`,
			newFetched: "2024-01-01T00:00:00Z",
			wantTotal:  2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
			if err != nil {
				t.Fatal(err)
			}
			if err := db.Exec("CREATE TABLE configs (key TEXT PRIMARY KEY, value TEXT, updated_at DATETIME)").Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Exec("INSERT INTO configs (key, value, updated_at) VALUES (?, ?, ?)", "cache", tt.oldValue, time.Now()).Error; err != nil {
				t.Fatal(err)
			}
			newValue := `{"total":2,"fetched_at":"` + tt.newFetched + `"}`
			upsert := "INSERT INTO configs (key, value, updated_at) VALUES (?, ?, ?) " +
				"ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at " +
				"WHERE CASE WHEN json_valid(configs.value) AND json_type(configs.value, '$.fetched_at') = 'text' " +
				"THEN COALESCE(julianday(json_extract(configs.value, '$.fetched_at')) <= " +
				"julianday(json_extract(EXCLUDED.value, '$.fetched_at')), 1) " +
				"ELSE 1 END"
			if err := db.Exec(upsert, "cache", newValue, time.Now()).Error; err != nil {
				t.Fatal(err)
			}
			var got struct {
				Value string
			}
			if err := db.Table("configs").Select("value").Where("key = ?", "cache").Scan(&got).Error; err != nil {
				t.Fatal(err)
			}
			want := `"total":` + string(rune('0'+tt.wantTotal))
			found := false
			for i := 0; i+len(want) <= len(got.Value); i++ {
				if got.Value[i:i+len(want)] == want {
					found = true
				}
			}
			if !found {
				t.Fatalf("cache value = %s, want total %d", got.Value, tt.wantTotal)
			}
		})
	}
}

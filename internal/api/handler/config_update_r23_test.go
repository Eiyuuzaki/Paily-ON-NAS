package handler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestConfigHandlerUpdateR23ConcurrentETagSQLite(t *testing.T) {
	gin.SetMode(gin.TestMode)

	dsn := filepath.Join(t.TempDir(), "config_r23.db")
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sql db: %v", err)
	}
	sqlDB.SetMaxOpenConns(4)
	t.Cleanup(func() {
		_ = sqlDB.Close()
	})
	if err := db.AutoMigrate(&model.Config{}); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	if err := db.Create(&model.Config{Key: "dist_max_nodes", Value: "10"}).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}
	var seed model.Config
	if err := db.First(&seed).Error; err != nil {
		t.Fatalf("read seed: %v", err)
	}
	oldETag := configETag([]model.Config{seed})
	h := &ConfigHandler{db: db}

	const n = 8
	start := make(chan struct{})
	ready := sync.WaitGroup{}
	ready.Add(n)
	results := make(chan struct {
		status int
		value  string
	}, n)

	for i := 0; i < n; i++ {
		i := i
		value := fmt.Sprintf("%d", 20+i)
		go func() {
			ready.Done()
			<-start
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			body := fmt.Sprintf(`{"dist_max_nodes":%q}`, value)
			c.Request = httptest.NewRequest(http.MethodPut, "/config", strings.NewReader(body))
			c.Request.Header.Set("If-Match", oldETag)
			h.Update(c)
			results <- struct {
				status int
				value  string
			}{status: w.Code, value: value}
		}()
	}
	ready.Wait()
	close(start)

	counts := map[int]int{}
	winner := ""
	for i := 0; i < n; i++ {
		res := <-results
		counts[res.status]++
		if res.status == http.StatusOK {
			winner = res.value
		}
	}
	if counts[http.StatusOK] != 1 {
		t.Fatalf("want exactly one 200, got %d (statuses: %v)", counts[http.StatusOK], counts)
	}
	if counts[http.StatusConflict] != n-1 {
		t.Fatalf("want %d 409, got %d (statuses: %v)", n-1, counts[http.StatusConflict], counts)
	}
	if counts[http.StatusInternalServerError] != 0 {
		t.Fatalf("want no 500, got %d (statuses: %v)", counts[http.StatusInternalServerError], counts)
	}
	var got model.Config
	if err := db.First(&got).Error; err != nil {
		t.Fatalf("read final: %v", err)
	}
	if got.Value != winner {
		t.Fatalf("final value = %q, want winner %q", got.Value, winner)
	}
}

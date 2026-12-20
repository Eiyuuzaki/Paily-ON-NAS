package workerhealth

import (
	"sync"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"gorm.io/gorm/schema"
)

func TestWorkerIDSchemaSizes(t *testing.T) {
	cache := &sync.Map{}
	namer := schema.NamingStrategy{}

	workerSchema, err := schema.Parse(&model.WorkerHealth{}, cache, namer)
	if err != nil {
		t.Fatal(err)
	}
	if got := workerSchema.LookUpField("WorkerID").Size; got != MaxWorkerIDLen {
		t.Fatalf("WorkerHealth.WorkerID size = %d, want %d", got, MaxWorkerIDLen)
	}

	historySchema, err := schema.Parse(&model.WorkerHealthHistory{}, cache, namer)
	if err != nil {
		t.Fatal(err)
	}
	if got := historySchema.LookUpField("WorkerID").Size; got != MaxWorkerIDLen {
		t.Fatalf("WorkerHealthHistory.WorkerID size = %d, want %d", got, MaxWorkerIDLen)
	}
}

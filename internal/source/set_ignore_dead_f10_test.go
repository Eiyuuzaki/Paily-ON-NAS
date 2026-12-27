package source

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func newF10Service(t *testing.T) (*Service, *gorm.DB) {
	t.Helper()

	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "f10.sqlite")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	// Close the pool before TempDir cleanup: Windows cannot delete a
	// SQLite file that is still open (backlog B5).
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Source{}); err != nil {
		t.Fatal(err)
	}
	return NewService(db, nil), db
}

func createF10Source(t *testing.T, db *gorm.DB) uuid.UUID {
	t.Helper()

	id := uuid.New()
	if err := db.Create(&model.Source{ID: id}).Error; err != nil {
		t.Fatal(err)
	}
	return id
}

func TestSetIgnoreDeadF10Toggle(t *testing.T) {
	service, db := newF10Service(t)
	id := createF10Source(t, db)

	for _, want := range []bool{true, false} {
		got, err := service.SetIgnoreDead(t.Context(), id, want)
		if err != nil {
			t.Fatal(err)
		}
		if got.IgnoreDead != want {
			t.Fatalf("returned ignore_dead = %v, want %v", got.IgnoreDead, want)
		}

		var stored model.Source
		if err := db.First(&stored, "id = ?", id).Error; err != nil {
			t.Fatal(err)
		}
		if stored.IgnoreDead != want {
			t.Fatalf("stored ignore_dead = %v, want %v", stored.IgnoreDead, want)
		}
	}
}

func TestSetIgnoreDeadF10NotFound(t *testing.T) {
	service, _ := newF10Service(t)

	_, err := service.SetIgnoreDead(t.Context(), uuid.New(), true)
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("error = %v, want gorm.ErrRecordNotFound", err)
	}
}

func TestSetIgnoreDeadF10UpdateFailureIsAtomic(t *testing.T) {
	service, db := newF10Service(t)
	id := createF10Source(t, db)

	const callbackName = "f10_inject_update_error"
	err := db.Callback().Update().Before("gorm:update").Register(callbackName, func(tx *gorm.DB) {
		tx.AddError(errors.New("injected update error"))
	})
	if err != nil {
		t.Fatal(err)
	}

	// The read-back and write share the same transaction, so an injected write
	// failure must roll back the transaction rather than leave a partial update.
	_, setErr := service.SetIgnoreDead(t.Context(), id, true)
	if removeErr := db.Callback().Update().Remove(callbackName); removeErr != nil {
		t.Fatal(removeErr)
	}
	if setErr == nil {
		t.Fatal("SetIgnoreDead returned nil error")
	}

	var stored model.Source
	if err := db.First(&stored, "id = ?", id).Error; err != nil {
		t.Fatal(err)
	}
	if stored.IgnoreDead {
		t.Fatal("ignore_dead changed despite the failed transaction")
	}
}

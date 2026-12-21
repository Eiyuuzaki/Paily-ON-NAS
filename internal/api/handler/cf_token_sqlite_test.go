package handler

import (
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

type cfTokenNoteFixture struct {
	ID   int
	Note *string
}

func TestCFTokenNoteSQLite(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&cfTokenNoteFixture{}); err != nil {
		t.Fatal(err)
	}
	note := "operator note"
	accounts := []cfTokenNoteFixture{{ID: 1, Note: &note}, {ID: 2}}
	if err := db.Create(&accounts).Error; err != nil {
		t.Fatal(err)
	}
	want := []string{"operator note | has_token=true", "has_token=true"}
	for attempt := 0; attempt < 2; attempt++ {
		for i, account := range accounts {
			if err := db.Model(&cfTokenNoteFixture{}).Where("id = ?", account.ID).
				Update("note", gorm.Expr(cfTokenNoteSQL(db.Dialector.Name()))).Error; err != nil {
				t.Fatal(err)
			}
			var got cfTokenNoteFixture
			if err := db.First(&got, account.ID).Error; err != nil {
				t.Fatal(err)
			}
			if got.Note == nil {
				t.Fatalf("attempt %d, account %d: note is NULL", attempt+1, account.ID)
			}
			if *got.Note != want[i] {
				t.Fatalf("attempt %d, account %d: note = %q, want %q", attempt+1, account.ID, *got.Note, want[i])
			}
		}
	}
}

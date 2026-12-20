package handler

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
)

const a33Token = "fixture-token"

func a33AssertToken(t *testing.T, path string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != a33Token {
		t.Fatalf("read %s: got %q, error %v; want fixture token", path, got, err)
	}
}

func a33AssertAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("stat %s: got %v, want not-exist", path, err)
	}
}

func TestTokenStagingA33(t *testing.T) {
	t.Setenv("CF_TOKEN_DIR", t.TempDir())
	id := uuid.New()
	if err := writeTokenFile(id, a33Token); err != nil {
		t.Fatal(err)
	}
	staged, err := stageTokenForDelete(id)
	if err != nil || !staged {
		t.Fatalf("stage: got (%v, %v), want (true, nil)", staged, err)
	}
	a33AssertAbsent(t, cfTokenPath(id))
	a33AssertToken(t, cfTokenStagingPath(id))
	if err := restoreStagedToken(id); err != nil {
		t.Fatal(err)
	}
	a33AssertToken(t, cfTokenPath(id))
	a33AssertAbsent(t, cfTokenStagingPath(id))
	staged, err = stageTokenForDelete(id)
	if err != nil || !staged {
		t.Fatalf("restage: got (%v, %v), want (true, nil)", staged, err)
	}
	if err := discardStagedToken(id); err != nil {
		t.Fatal(err)
	}
	a33AssertAbsent(t, cfTokenPath(id))
	a33AssertAbsent(t, cfTokenStagingPath(id))
	if staged, err := stageTokenForDelete(id); err != nil || staged {
		t.Fatalf("stage absent token: got (%v, %v), want (false, nil)", staged, err)
	}
}

func TestCleanupTokenStagingA33(t *testing.T) {
	for _, tt := range []struct {
		name          string
		accountExists bool
		tokenExists   bool
	}{
		{"existing account", true, false},
		{"deleted account", false, false},
		{"new token already present", true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("CF_TOKEN_DIR", t.TempDir())
			id := uuid.New()
			if err := os.WriteFile(cfTokenStagingPath(id), []byte(a33Token), 0600); err != nil {
				t.Fatal(err)
			}
			if tt.tokenExists {
				if err := writeTokenFile(id, "replacement-token"); err != nil {
					t.Fatal(err)
				}
			}
			step := dbtest.Step{SQL: "SELECT", Columns: "id"}
			if tt.accountExists {
				step.Rows = []dbtest.Row{{id.String()}}
			}
			if err := CleanupTokenStaging(context.Background(), dbtest.Open(t, step)); err != nil {
				t.Fatal(err)
			}
			a33AssertAbsent(t, cfTokenStagingPath(id))
			switch {
			case tt.tokenExists:
				got, err := os.ReadFile(cfTokenPath(id))
				if err != nil || string(got) != "replacement-token" {
					t.Fatalf("replacement token changed: got %q, error %v", got, err)
				}
			case tt.accountExists:
				a33AssertToken(t, cfTokenPath(id))
			default:
				a33AssertAbsent(t, cfTokenPath(id))
			}
		})
	}
}

func TestCleanupTokenStagingMissingDirectoryA33(t *testing.T) {
	t.Setenv("CF_TOKEN_DIR", filepath.Join(t.TempDir(), "missing"))
	if err := CleanupTokenStaging(context.Background(), dbtest.Open(t)); err != nil {
		t.Fatal(err)
	}
}

func TestCleanupTokenStagingInvalidNameA33(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CF_TOKEN_DIR", dir)
	path := filepath.Join(dir, "not-a-uuid.token.deleting")
	if err := os.WriteFile(path, []byte(a33Token), 0600); err != nil {
		t.Fatal(err)
	}
	if err := CleanupTokenStaging(context.Background(), dbtest.Open(t)); err != nil {
		t.Fatal(err)
	}
	a33AssertToken(t, path)
}

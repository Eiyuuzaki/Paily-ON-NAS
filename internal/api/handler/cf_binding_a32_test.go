package handler

import (
	"context"
	"crypto/sha256"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
)

func TestResolveAccountTagA32(t *testing.T) {
	id := uuid.New()
	update := func(noMatch bool) dbtest.Step {
		return dbtest.Step{
			SQL: `UPDATE "cf_accounts"`, Write: true, NoMatch: noMatch,
			Check: func(query string) {
				if !strings.Contains(query, "WHERE id = ") ||
					!strings.Contains(query, "AND COALESCE(account_tag, '') = ''") {
					t.Fatalf("automatic binding lacks its CAS predicate: %s", query)
				}
			},
		}
	}
	read := func(tag string) dbtest.Step {
		return dbtest.Step{SQL: "SELECT", Columns: "account_tag", Rows: []dbtest.Row{{tag}}}
	}
	tests := []struct {
		name    string
		current string
		visible []string
		steps   []dbtest.Step
		want    string
		wantErr string
	}{
		{
			name: "bound visible", current: "B", visible: []string{"A", "B"}, want: "B",
		},
		{
			name: "bound invisible", current: "B", visible: []string{"A"},
			wantErr: "bound CF account B is not visible to this token",
		},
		{
			name: "multiple unbound", visible: []string{"A", "B"},
			wantErr: "token sees 2 CF accounts; set account_tag to bind this account",
		},
		{
			name: "no visible accounts", current: "B",
			wantErr: "token has no account access",
		},
		{
			name: "automatic bind", visible: []string{"A"},
			steps: []dbtest.Step{update(false)}, want: "A",
		},
		// A single visible account is required to enter CAS. Thus a visible
		// explicit winner also equals that candidate (audit A-32).
		{
			name: "CAS loser uses explicit binding", visible: []string{"B"},
			steps: []dbtest.Step{update(true), read("B")}, want: "B",
		},
		{
			name: "CAS loser rejects invisible binding", visible: []string{"A"},
			steps:   []dbtest.Step{update(true), read("B")},
			wantErr: "bound CF account B is not visible to this token",
		},
		{
			name: "CAS loser still empty", visible: []string{"A"},
			steps:   []dbtest.Step{update(true), read("")},
			wantErr: "account binding is still empty",
		},
		{
			name: "CAS loser missing row", visible: []string{"A"},
			steps: []dbtest.Step{
				update(true),
				{SQL: "SELECT", Columns: "account_tag"},
			},
			wantErr: "read account binding:",
		},
		{
			name: "CAS loser reread failure", visible: []string{"A"},
			steps:   []dbtest.Step{update(true), {SQL: "SELECT", Err: dbtest.ErrRead}},
			wantErr: "read account binding:",
		},
		{
			name: "update error remains tolerant", visible: []string{"A"},
			steps: []dbtest.Step{{SQL: `UPDATE "cf_accounts"`, Write: true, Err: dbtest.ErrRead}},
			want:  "A",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// A11: binding re-reads the token file under tokenFileMu.
			dir := t.TempDir()
			t.Setenv("CF_TOKEN_DIR", dir)
			token := []byte("test-token")
			if err := os.WriteFile(filepath.Join(dir, id.String()+".token"), token, 0600); err != nil {
				t.Fatal(err)
			}
			h := NewCFHandler(dbtest.Open(t, tt.steps...))
			got, err := h.resolveAccountTag(context.Background(), id, tt.current, tt.visible, sha256.Sum256(token))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("got (%q, %v), want error containing %q", got, err, tt.wantErr)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("got (%q, %v), want (%q, nil)", got, err, tt.want)
			}
		})
	}
}

// A token file with a trailing newline must still bind: the hash compares
// raw file bytes on both sides.
func TestResolveAccountTagTrailingNewlineToken(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CF_TOKEN_DIR", dir)
	id := uuid.New()
	token := []byte("test-token\n")
	if err := os.WriteFile(filepath.Join(dir, id.String()+".token"), token, 0600); err != nil {
		t.Fatal(err)
	}
	h := NewCFHandler(dbtest.Open(t, dbtest.Step{
		SQL: `UPDATE "cf_accounts"`, Write: true,
		Check: func(query string) {
			if !strings.Contains(query, "WHERE id = ") ||
				!strings.Contains(query, "AND COALESCE(account_tag, '') = ''") {
				t.Fatalf("automatic binding lacks its CAS predicate: %s", query)
			}
		},
	}))
	got, err := h.resolveAccountTag(context.Background(), id, "", []string{"A"}, sha256.Sum256(token))
	if err != nil || got != "A" {
		t.Fatalf("got (%q, %v), want (%q, nil)", got, err, "A")
	}
}

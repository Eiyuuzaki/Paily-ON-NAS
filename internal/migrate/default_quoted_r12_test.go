package migrate

import (
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"gorm.io/gorm"
)

// R12/C residual: FormatConfig.Config carries a quoted string default
// (`default:'{}'`). GORM strips the quotes when parsing the tag, so
// normalizeMissingDefaults fills "{}" — not the literal "'{}'" — for a
// source table missing the config column. Pinned so a GORM upgrade that
// changes DefaultValue handling fails here instead of corrupting rows.
func TestNormalizeMissingDefaultsQuotedStringDefault(t *testing.T) {
	stmt := &gorm.Statement{DB: openA9TestSQLite(t)}
	if err := stmt.Parse(&model.FormatConfig{}); err != nil {
		t.Fatal(err)
	}
	rows := []model.FormatConfig{{FormatName: "clash"}}
	available := map[string]bool{"format_name": true, "updated_at": true}
	if err := normalizeMissingDefaults(stmt, available, &rows); err != nil {
		t.Fatal(err)
	}
	if rows[0].Config != "{}" {
		t.Fatalf("Config = %q, want %q", rows[0].Config, "{}")
	}
}

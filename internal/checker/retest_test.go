package checker

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cfquota"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
)

// B-L10: the tenth bind is the settings snapshot, and successful ordinary
// delivery records it even when either the snapshot or the node list is empty.
func TestGetNodesBindsAndClaimsRetestSnapshot(t *testing.T) {
	for _, snapshot := range []string{"", uuid.NewString()} {
		t.Run("snapshot="+snapshot, func(t *testing.T) {
			w := serveCheck(t, "/nodes", "",
				dbtest.Step{
					SQL: "configs", Columns: "key value",
					Rows: []dbtest.Row{{cfquota.RetestKey, snapshot}},
				},
				dbtest.Step{
					SQL: "WITH eg AS", Columns: "id",
					Args: dbtest.Row{
						int64(3), int64(2), int64(2), int64(3), int64(6),
						true, int64(70), int64(4), int64(24), snapshot,
					},
					Check: func(query string) {
						if !strings.Contains(query, "string_to_array($10::text, ',')") {
							t.Fatalf("snapshot placeholder moved: %s", query)
						}
						if strings.Contains(query, "FROM configs r") {
							t.Fatal("probe query rereads the live retest queue")
						}
					},
				},
				dbtest.Step{
					SQL: "INSERT INTO configs", Write: true,
					Args: dbtest.Row{cfquota.RetestClaimKey(""), snapshot},
				},
			)
			if w.Code != http.StatusOK {
				t.Fatalf("delivery: %d %s", w.Code, w.Body.String())
			}
		})
	}
}

func TestGetNodesClaimFailureDoesNotFailDelivery(t *testing.T) {
	w := serveCheck(t, "/nodes", "",
		dbtest.Step{SQL: "configs", Columns: "key value"},
		dbtest.Step{SQL: "WITH eg AS", Columns: "id"},
		dbtest.Step{SQL: "INSERT INTO configs", Write: true, Err: dbtest.ErrRead},
	)
	if w.Code != http.StatusOK {
		t.Fatalf("claim failure blocked delivery: %d %s", w.Code, w.Body.String())
	}
}

// B-L10: PostResults invokes this path only after persistence and supplies
// node IDs built from the onlyKnownNodes-filtered observation records.
func TestOrdinaryRoundConsumesClaimWithoutDroppingLaterAppend(t *testing.T) {
	account := uuid.NewString()
	later := uuid.NewString()
	node := uuid.New()
	h := &Handler{db: dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{
			SQL: "FOR UPDATE", Columns: "value",
			Args: dbtest.Row{cfquota.RetestClaimKey("edge")},
			Rows: []dbtest.Row{{account}},
		},
		dbtest.Step{
			SQL: "FOR UPDATE", Columns: "value",
			Args: dbtest.Row{cfquota.RetestKey},
			Rows: []dbtest.Row{{account + "," + later}},
		},
		dbtest.Step{
			SQL: "SELECT DISTINCT cf_account_id", Columns: "id",
			Args: dbtest.Row{node.String()},
			Rows: []dbtest.Row{{account}},
		},
		dbtest.Step{
			SQL: "SELECT a.id FROM cf_accounts", Columns: "id",
			Rows: []dbtest.Row{{account}},
		},
		dbtest.Step{
			SQL: "UPDATE configs", Write: true,
			Args: dbtest.Row{later, cfquota.RetestKey},
		},
		dbtest.Step{
			SQL: "UPDATE configs", Write: true,
			Args: dbtest.Row{cfquota.RetestClaimKey("edge")},
		},
		dbtest.Step{SQL: "COMMIT", Write: true},
	)}

	h.consumeRoundRetest(context.Background(), "edge", false, []uuid.UUID{node})
}

func TestUrgentRoundNeverConsumesOrdinaryRetest(t *testing.T) {
	h := &Handler{db: dbtest.Open(t)}
	h.consumeRoundRetest(context.Background(), "edge", true, []uuid.UUID{uuid.New()})
}

func TestRetestConsumeFailureIsBestEffort(t *testing.T) {
	h := &Handler{db: dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{SQL: "FOR UPDATE", Err: dbtest.ErrRead},
		dbtest.Step{SQL: "ROLLBACK", Write: true},
	)}

	// Persistence has already succeeded; this path logs instead of returning
	// an error that could turn the acknowledged submission into a 500.
	h.consumeRoundRetest(context.Background(), "edge", false, []uuid.UUID{uuid.New()})
}

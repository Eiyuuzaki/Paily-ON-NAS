package checker

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cfquota"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
	"github.com/google/uuid"
)

// B-L10: the eleventh bind is the settings snapshot, and successful ordinary
// delivery records it even when either the snapshot or the node list is empty.
// The delivery must carry a run id: unbound deliveries record no claim (F05).
// pruneSteps scripts ClaimRetest's queue-TTL prune for a one-account
// snapshot with no queued-at stamp yet: lock queue and stamps, write
// the first-sighting stamp, commit. The claim write follows separately.
func pruneSteps(snapshot string) []dbtest.Step {
	steps := []dbtest.Step{
		{SQL: "BEGIN", Write: true},
		{SQL: "FOR UPDATE", Columns: "value", Args: dbtest.Row{cfquota.RetestKey}, Rows: []dbtest.Row{{snapshot}}},
		{SQL: "FOR UPDATE", Columns: "value", Args: dbtest.Row{cfquota.RetestQueuedAtKey}},
	}
	if snapshot != "" {
		// First sighting stamps the unstamped entry.
		steps = append(steps, dbtest.Step{SQL: "INSERT INTO configs", Write: true})
	}
	return append(steps, dbtest.Step{SQL: "COMMIT", Write: true})
}

func TestGetNodesBindsAndClaimsRetestSnapshot(t *testing.T) {
	for _, snapshot := range []string{"", uuid.NewString()} {
		t.Run("snapshot="+snapshot, func(t *testing.T) {
			steps := []dbtest.Step{
				{
					SQL: "configs", Columns: "key value",
					Rows: []dbtest.Row{{cfquota.RetestKey, snapshot}},
				},
				{
					SQL: "WITH eg AS", Columns: "id",
					// Args dropped: the probation cutoff is now a Go-bound
					// timestamp (R3-01); the snapshot position is pinned
					// by the Check below.
					Check: func(query string) {
						if !strings.Contains(query, "strpos(',' || $11 || ',', ',' || dead_stats.cf_account_id::text || ',') > 0") {
							t.Fatalf("snapshot placeholder moved: %s", query)
						}
						if strings.Contains(query, "FROM configs r") {
							t.Fatal("probe query rereads the live retest queue")
						}
					},
				},
			}
			// The prune runs on every delivery, empty snapshot included.
			steps = append(steps, pruneSteps(snapshot)...)
			// Args dropped: putConfig now also binds a Go timestamp (F1-4).
			steps = append(steps, dbtest.Step{SQL: "INSERT INTO configs", Write: true})
			w := serveCheck(t, "/nodes?run_id=1", "", steps...)
			if w.Code != http.StatusOK {
				t.Fatalf("delivery: %d %s", w.Code, w.Body.String())
			}
		})
	}
}

func TestGetNodesClaimFailureDoesNotFailDelivery(t *testing.T) {
	steps := []dbtest.Step{
		{SQL: "configs", Columns: "key value"},
		{SQL: "WITH eg AS", Columns: "id"},
	}
	steps = append(steps, pruneSteps("")...)
	steps = append(steps, dbtest.Step{SQL: "INSERT INTO configs", Write: true, Err: dbtest.ErrRead})
	w := serveCheck(t, "/nodes?run_id=1", "", steps...)
	if w.Code != http.StatusOK {
		t.Fatalf("claim failure blocked delivery: %d %s", w.Code, w.Body.String())
	}
}

// F05: a delivery without X-Check-Run-Id still succeeds but records no
// claim — after the queue-TTL prune steps there is no claim INSERT, so
// any claim write fails the test — leaving the queue for the next bound
// round (or for TTL expiry).
func TestGetNodesUnboundDeliveryRecordsNoClaim(t *testing.T) {
	snapshot := uuid.NewString()
	steps := []dbtest.Step{
		{
			SQL: "configs", Columns: "key value",
			Rows: []dbtest.Row{{cfquota.RetestKey, snapshot}},
		},
		{SQL: "WITH eg AS", Columns: "id"},
	}
	steps = append(steps, pruneSteps(snapshot)...)
	w := serveCheck(t, "/nodes", "", steps...)
	if w.Code != http.StatusOK {
		t.Fatalf("unbound delivery: %d %s", w.Code, w.Body.String())
	}
}

// B-L10: PostResults invokes this path only after persistence and supplies
// node IDs built from the onlyKnownNodes-filtered observation records.
func TestOrdinaryRoundConsumesClaimWithoutDroppingLaterAppend(t *testing.T) {
	account := uuid.NewString()
	later := uuid.NewString()
	node := uuid.New()
	runID := uuid.New()
	claim := fmt.Sprintf(`{"v":2,"run":%q,"targets":{%q:[%q]}}`, runID.String(), account, node.String())
	h := &Handler{db: dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{
			SQL: "FOR UPDATE", Columns: "value",
			Args: dbtest.Row{cfquota.RetestClaimKey("edge")},
			Rows: []dbtest.Row{{claim}},
		},
		dbtest.Step{
			SQL: "FOR UPDATE", Columns: "value",
			Args: dbtest.Row{cfquota.RetestKey},
			Rows: []dbtest.Row{{account + "," + later}},
		},
		dbtest.Step{
			SQL: "SELECT a.id FROM cf_accounts", Columns: "id",
			Rows: []dbtest.Row{{account}},
		},
		dbtest.Step{
			SQL: "FOR UPDATE", Columns: "value",
			Args: dbtest.Row{cfquota.RetestGenerationsKey},
		},
		dbtest.Step{
			SQL: "FOR UPDATE", Columns: "value",
			Args: dbtest.Row{cfquota.RetestQueuedAtKey},
		},
		// Args dropped: ConsumeRetest updates now bind a Go timestamp (F1-4).
		dbtest.Step{SQL: "UPDATE configs", Write: true},
		dbtest.Step{SQL: "UPDATE configs", Write: true},
		dbtest.Step{SQL: "COMMIT", Write: true},
	)}

	h.consumeRoundRetest(context.Background(), "edge", false, runID, []uuid.UUID{node})
}

func TestUrgentRoundNeverConsumesOrdinaryRetest(t *testing.T) {
	h := &Handler{db: dbtest.Open(t)}
	h.consumeRoundRetest(context.Background(), "edge", true, uuid.New(), []uuid.UUID{uuid.New()})
}

func TestRetestConsumeFailureIsBestEffort(t *testing.T) {
	h := &Handler{db: dbtest.Open(t,
		dbtest.Step{SQL: "BEGIN", Write: true},
		dbtest.Step{SQL: "FOR UPDATE", Err: dbtest.ErrRead},
		dbtest.Step{SQL: "ROLLBACK", Write: true},
	)}

	// Persistence has already succeeded; this path logs instead of returning
	// an error that could turn the acknowledged submission into a 500.
	h.consumeRoundRetest(context.Background(), "edge", false, uuid.New(), []uuid.UUID{uuid.New()})
}

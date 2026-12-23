package distribution

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtest"
)

// R12/B-1: cfgExpire must run from query completion, not from the instant
// configSnapshot was entered. A refresh slower than the backoff/TTL used to
// publish an already-expired deadline, so every request re-entered the write
// lock and re-queried a struggling DB. The dbtest Check hook sleeps inside
// the query to simulate that slow refresh.
func TestConfigSnapshotSlowRefreshExpireFromCompletion(t *testing.T) {
	const slow = 200 * time.Millisecond
	sleep := func(string) { time.Sleep(slow) }

	t.Run("success TTL", func(t *testing.T) {
		t.Cleanup(func() {
			SetPerEgressCap(DefaultPerEgressMax)
			SetOtherMinScore(DefaultOtherMinScore)
			SetSelfBuiltMinScore(DefaultSelfBuiltMinScore)
			SetOtherFallbackMin(DefaultOtherFallbackMin)
			SetSameServerDedup(true)
		})
		db := dbtest.Open(t, dbtest.Step{
			SQL:     "configs",
			Columns: "key value",
			Rows:    []dbtest.Row{{"dist_other_min_score", "0.83"}},
			Check:   sleep,
		})
		h := &Handler{db: db}
		before := time.Now()
		if _, _, err := h.configSnapshot(context.Background()); err != nil {
			t.Fatal(err)
		}
		if want := before.Add(configCacheTTL + slow/2); !h.cfgExpire.After(want) {
			t.Fatalf("cfgExpire = %v, want after %v (TTL from completion, not entry)", h.cfgExpire, want)
		}
	})

	t.Run("failure backoff", func(t *testing.T) {
		db := dbtest.Open(t, dbtest.Step{SQL: "configs", Err: dbtest.ErrRead, Check: sleep})
		h := &Handler{db: db}
		before := time.Now()
		if _, _, err := h.configSnapshot(context.Background()); !errors.Is(err, dbtest.ErrRead) {
			t.Fatalf("snapshot error = %v, want injected read failure", err)
		}
		if want := before.Add(configFailBackoff + slow/2); !h.cfgExpire.After(want) {
			t.Fatalf("cfgExpire = %v, want after %v (backoff from failure, not entry)", h.cfgExpire, want)
		}
	})
}

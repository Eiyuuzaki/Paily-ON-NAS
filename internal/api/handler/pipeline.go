package handler

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Eiyuuzaki/paily-on-nas/internal/api/response"
	"github.com/Eiyuuzaki/paily-on-nas/internal/checkqueue"
	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog/log"
)

// pipelineTimeLayouts are the text forms a time aggregate can arrive in.
// PostgreSQL timestamptz values reach database/sql as time.Time and are
// rendered RFC3339Nano when scanned into a string; the glebarez/modernc
// SQLite driver returns the stored text verbatim, whose shape depends on
// how the row was written (driver-bound time.Time, RFC3339 text, or a
// zone-less UTC stamp).
var pipelineTimeLayouts = []string{
	time.RFC3339Nano,
	"2006-01-02 15:04:05.999999999-07:00",
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02T15:04:05.999999999",
	"2006-01-02 15:04:05.999999999",
}

// parsePipelineTime converts one scanned aggregate value. Zone-less
// stamps are read as UTC, matching how the writers stamp them. Only a
// SQL NULL (nil) means "no rows yet": a present-but-empty stamp is
// corrupt data (min() would otherwise surface it as a healthy null)
// and must fail loudly like any other unrecognised shape.
func parsePipelineTime(raw *string) (*time.Time, error) {
	if raw == nil {
		return nil, nil
	}
	s := strings.TrimSpace(*raw)
	for _, layout := range pipelineTimeLayouts {
		if ts, err := time.ParseInLocation(layout, s, time.UTC); err == nil {
			utc := ts.UTC()
			return &utc, nil
		}
	}
	return nil, fmt.Errorf("unrecognised pipeline timestamp %q", s)
}

// PipelineHealth is admin-only. It does not render subscriptions, start probes,
// or confuse a database outage with an idle system. /health stays a liveness probe.
func (s *Server) PipelineHealth(c *gin.Context) {
	// The time aggregates are scanned as text and parsed in Go: on SQLite
	// max()/min() over a datetime column carries no declared type, so the
	// driver hands back a string and scanning it into *time.Time fails
	// with "unsupported Scan" as soon as any source table is non-empty
	// (R12/A-2). PostgreSQL renders the same aggregates as RFC3339Nano
	// text, which parsePipelineTime also accepts.
	var raw struct {
		LastFetch     *string
		LastCheck     *string
		LastProcessed *string
		Unfinished    int64
		OldestWork    *string
		UrgentReady   int64
		UrgentLeased  int64
		OldestUrgent  *string
	}
	// F1-4: bind "now" from Go (now() is PostgreSQL-only); FILTER is
	// supported by SQLite >= 3.30.
	now := time.Now().UTC()
	db := s.stats.db.WithContext(c.Request.Context())
	err := db.Raw(`SELECT
  (SELECT max(fetched_at) FROM source_fetch_histories WHERE success) AS last_fetch,
  (SELECT max(completed_at) FROM checker_runs) AS last_check,
  (SELECT max(finished_at) FROM check_works) AS last_processed,
  (SELECT count(*) FROM check_works WHERE finished_at IS NULL) AS unfinished,
  (SELECT min(created_at) FROM check_works WHERE finished_at IS NULL) AS oldest_work,
  (?) AS urgent_ready,
  count(*) FILTER (WHERE run_id IS NOT NULL AND lease_until > ?) AS urgent_leased,
  min(created_at) AS oldest_urgent FROM urgent_checks`, checkqueue.ReadyCountQuery(db, now), now).Scan(&raw).Error
	if err != nil {
		log.Error().Err(err).Msg("pipeline health: failed to read pipeline state")
		response.InternalError(c, "failed to read pipeline state")
		return
	}
	var row struct {
		LastFetch     *time.Time `json:"last_fetch_success"`
		LastCheck     *time.Time `json:"last_check_commit"`
		LastProcessed *time.Time `json:"last_processed"`
		Unfinished    int64      `json:"unfinished_rounds"`
		OldestWork    *time.Time `json:"oldest_unfinished"`
		UrgentReady   int64      `json:"urgent_ready"`
		UrgentLeased  int64      `json:"urgent_leased"`
		OldestUrgent  *time.Time `json:"oldest_urgent"`
	}
	row.Unfinished = raw.Unfinished
	row.UrgentReady = raw.UrgentReady
	row.UrgentLeased = raw.UrgentLeased
	for _, field := range []struct {
		raw *string
		dst **time.Time
	}{
		{raw.LastFetch, &row.LastFetch},
		{raw.LastCheck, &row.LastCheck},
		{raw.LastProcessed, &row.LastProcessed},
		{raw.OldestWork, &row.OldestWork},
		{raw.OldestUrgent, &row.OldestUrgent},
	} {
		ts, err := parsePipelineTime(field.raw)
		if err != nil {
			log.Error().Err(err).Msg("pipeline health: failed to parse pipeline timestamp")
			response.InternalError(c, "failed to read pipeline state")
			return
		}
		*field.dst = ts
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"as_of": time.Now().UTC(), "activity": row, "cache": s.aliveCache.Status()})
}

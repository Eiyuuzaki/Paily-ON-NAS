package checker

import "fmt"

// probeSetQuery selects the nodes one check round should probe.
//
// The placeholder order must match the argument list in GetNodes.
//
// IMPORTANT: never write a bare question mark inside this string — not as a
// JSONB operator, not in a comment. GORM's positional binder rewrites every
// literal question mark into a placeholder, which shifted the arguments and
// made /api/v1/check/nodes return 500 (2026-12-05). Use jsonb_exists()
// instead of the containment operator.
func probeSetQuery(dialect string) string {
	cutoffPredicate := "created_at > ?"
	if dialect == "sqlite" {
		cutoffPredicate = "julianday(created_at) > julianday(?)"
	}

	rotationOrder := rotationOrderExpr(dialect)
	retestContains := idListContainsExpr("?", "dead_stats.cf_account_id", dialect)
	exhaustedContains := idListContainsExpr("q.value", "n.cf_account_id", dialect)
	intervalPredicate := `last_checked <= now() - CASE
		            WHEN last_ok IS NULL OR last_checked - last_ok > interval '24 hours' THEN interval '24 hours'
		            WHEN last_checked - last_ok > interval '6 hours' THEN interval '8 hours'
		            WHEN last_checked - last_ok > interval '2 hours' THEN interval '4 hours'
		            ELSE interval '2 hours'
		          END`
	if dialect == "sqlite" {
		intervalPredicate = `last_checked <= datetime('now', CASE
		            WHEN last_ok IS NULL OR (julianday(last_checked) - julianday(last_ok)) > 1.0 THEN '-24 hours'
		            WHEN (julianday(last_checked) - julianday(last_ok)) > 0.25 THEN '-8 hours'
		            WHEN (julianday(last_checked) - julianday(last_ok)) > (1.0/12) THEN '-4 hours'
		            ELSE '-2 hours'
		          END)`
	}

	return fmt.Sprintf(`
		WITH eg AS (
		    -- Egress identity groups nodes that share one Cloudflare Worker.
		    -- A CF entry pool publishes hundreds of entry IPs that all dial the
		    -- same Worker (measured 2026-11-21: 325 alive CF nodes, 321 distinct
		    -- servers, 2 distinct servernames). Partitioning those by the entry
		    -- IP treats 321 copies of one backend as independent evidence, so
		    -- every entry was probed every round. Grouping by servername+region
		    -- collapses them to a handful of representatives (325 -> 12) while
		    -- leaving every non-CF node on its own server key, unchanged.
		    -- Decoded via jsonb->>'name', never a substring test on raw: the entry
		    -- swap re-serialises the JSON with spaces (see egressIdentity).
		    SELECT id, server, region, last_probe_at, last_direct_check_at, score,
		               -- Judge by "has a real SNI and the dial target is an IP", never by
		               -- the node's name prefix: one Worker is published under several
		               -- naming schemes (CF-US-58, HKG-013, ...), and keying on 'CF-%%'
		               -- left 149 of 439 entries as their own egress key, so all of them
		               -- were probed every round. Measured 2026-11-22: all 439 carry
		               -- servername=relay.example.com across distinct entry IPs, i.e. one
		               -- Worker and one quota. Matches distribution.egressIdentity(),
		               -- which has always used the SNI+IP test.
		               %s AS egress_key
		    FROM nodes
		    WHERE archived_at IS NULL AND alive = true
		), ranked AS (
		    SELECT id, egress_key, last_probe_at, last_direct_check_at,
		           row_number() OVER (PARTITION BY egress_key
		               ORDER BY coalesce(last_probe_at, last_direct_check_at) NULLS FIRST,
		                        %s) AS rn,
		           count(*) OVER (PARTITION BY egress_key) AS total
		    FROM eg
		), reps AS (
		    SELECT id FROM ranked WHERE total <= ? OR rn <= ?
		    UNION
		    -- Exploration is a GLOBAL budget, not a per-group multiplier: the
		    -- old branch (rn <= slots*5) silently turned the default 6 slots
		    -- into "first 30 of every group", overriding the representative
		    -- cap (audit 2-5). Candidates are the nodes the representative
		    -- branch did not take, stalest first, capped in total.
		    SELECT id FROM (
		        SELECT id
		        FROM ranked
		        WHERE rn > ? AND total > ?
		        ORDER BY coalesce(last_probe_at, last_direct_check_at) NULLS FIRST,
		                 %s
		        LIMIT ?
		    ) explored
		    UNION
		    SELECT id FROM (
		        SELECT id,
		            row_number() OVER (PARTITION BY region ORDER BY score DESC, %s) AS rgn,
		            count(*) OVER (PARTITION BY region) AS rtotal
		        FROM nodes
		        WHERE archived_at IS NULL AND alive = true AND coalesce(region, '') <> ''
		    ) region_ranked WHERE rtotal <= 3 OR rgn <= 1
		    UNION
		    -- Every node that could reach a subscription but carries no data-path
		    -- verdict yet. Sampling alone cannot cover them: a large egress group
		    -- only ever probes its first few members, so a node deep in the group
		    -- can stay unverified for days while distribution keeps shipping it.
		    -- Measured 2026-12-05: 243 of 736 alive nodes had no verdict, and 21 of
		    -- the 100 distributed nodes were among them — one of which (CF-TG3-NRT-07)
		    -- had been dead since 04:58 while holding score 1.000.
		    --
		    -- The set is bounded by distribution's own eligibility rules so this
		    -- cannot grow into a full sweep: only nodes that could actually be
		    -- shipped are forced in.
		    SELECT n.id FROM nodes n
		    WHERE n.archived_at IS NULL AND n.alive = true
		      AND coalesce(n.region, '') <> ''
		      AND ?
		      AND NOT EXISTS (
		          SELECT 1 FROM node_deep_checks d
		          WHERE d.node_id = n.id AND d.source = 'direct'
		            -- Dirty legacy metadata carries no verdict, not a query
		            -- failure that stops fleet probing (audit2 Astra-06).
		            AND %s
		      )
		      AND n.score * 100 >= ?
		    UNION
		    -- Every S-grade node is re-checked every round. A large egress group
		    -- (one Worker, many entry IPs) only gets check_rep_per_server
		    -- representatives; with a 12h node_max_stale_hours window a 139-node
		    -- group goes stale before its turn and distribution falls back to
		    -- whatever low grade is fresh (2026-12-22: 16 S in one cf-cfly US
		    -- group, 15 stale, two B shipped). S is the quality band the pool
		    -- must keep alive, so make its re-check unconditional.
		    SELECT id FROM nodes
		    WHERE archived_at IS NULL AND alive = true
		      AND score >= ?
		), dead_stats AS (
		    SELECT n.id,
		           n.cf_account_id,
		           n.created_at,
		           count(c.id) AS checks,
		           max(c.checked_at) AS last_checked,
		           max(c.checked_at) FILTER (WHERE c.latency_ms >= 0) AS last_ok
		    FROM nodes n
		    LEFT JOIN node_initial_checks c ON c.node_id = n.id
		    WHERE n.archived_at IS NULL AND n.alive = false
		    GROUP BY n.id
		), dead_due AS (
		    -- Due stays true until a real observation arrives, independent of
		    -- cron phase, skipped runs or changes to the polling interval.
		    SELECT id FROM dead_stats
		    -- Probation only for entries that are actually new. Without the age
		    -- bound the clause below never expires and every long-dead node with
		    -- few samples is probed every round forever.
		    WHERE (checks < ? AND %s)
		       -- An account whose quota just reset is retested in full, once.
		       -- Recovery must not depend on the rotation tier: a fleet that sat
		       -- out an outage has no recent success to schedule on, so waiting
		       -- for its turn would stretch recovery across many hours.
		       OR %s
		       OR last_checked IS NULL
		       OR %s
		)
		SELECT * FROM nodes n
		WHERE n.archived_at IS NULL
		  AND (n.cf_account_id IS NULL OR NOT EXISTS (
		      -- Skip accounts that have spent their Workers daily quota. Probing
		      -- them records failures for a node whose only problem is its owner's
		      -- traffic, and rotation keys on time since last success, so those
		      -- recorded failures would keep the fleet out for hours after the
		      -- quota reset. Leaving the node unprobed keeps its state untouched
		      -- and costs nothing while the account cannot serve anyway.
		      --
		      -- The set is read as a plain list, never by casting the usage JSON:
		      -- configs contains blank values and Postgres may evaluate a cast on
		      -- rows this query would not have selected, which turned a blank
		      -- config into a failed node query on 2026-11-21.
		      SELECT 1 FROM configs q
		      WHERE q.key = 'cf_exhausted_ids'
		        AND %s
		      -- The published list is only valid for its UTC day (cfquota.DayKey):
		      -- after the midnight reset a stale list must not keep filtering.
		      AND %s
		  ))
		  AND (
		       -- One rule for dead nodes, in dead_due. A second "fewer than
		       -- proofRounds checks" test used to sit here and, being unbounded by
		       -- age, re-probed every long-dead node every round: measured
		       -- 2026-11-22, 220 nodes never escaped it and dominated the
		       -- initial phase. Two rules for one decision is how that happened.
		       (n.alive = false AND n.id IN (SELECT id FROM dead_due))
		       OR (n.alive = true AND n.id IN (SELECT id FROM reps))
		  )`,
		egressKeyExpr(dialect),
		rotationOrder,
		rotationOrder,
		rotationOrder,
		verdictBooleanExpr("d.metadata", dialect),
		cutoffPredicate,
		retestContains,
		intervalPredicate,
		exhaustedContains,
		exhaustedDayPredicate(dialect),
	)
}

package cache

import "github.com/Eiyuuzaki/paily-on-nas/internal/db/dbtime"

func rebuildLatencySQL(dialect string) string {
	if dialect == "sqlite" {
		checked := dbtime.ColumnSQL(dialect, "checked_at")
		return `
SELECT node_id, checker_tag, latency_ms
FROM (
	SELECT node_id, checker_tag, latency_ms,
	       ROW_NUMBER() OVER (PARTITION BY node_id, checker_tag ORDER BY ` + checked + ` DESC, id DESC) AS rn
	FROM node_initial_checks
	WHERE node_id IN ?
) ranked
WHERE rn = 1`
	}
	return `
SELECT DISTINCT ON (node_id, checker_tag) node_id, checker_tag, latency_ms
FROM node_initial_checks
WHERE node_id IN ?
ORDER BY node_id, checker_tag, checked_at DESC, id DESC`
}

func rebuildDeepSQL(dialect string) string {
	if dialect == "sqlite" {
		checked := dbtime.ColumnSQL(dialect, "checked_at")
		return `
WITH latest AS (
	SELECT node_id, checker_tag, streaming_result, metadata, checked_at,
	       ROW_NUMBER() OVER (PARTITION BY node_id, checker_tag ORDER BY ` + checked + ` DESC, id DESC) AS rn
	FROM node_deep_checks
	WHERE node_id IN ? AND source = 'direct'
), latest_speed AS (
	SELECT node_id, checker_tag, speed_kbps, checked_at,
	       ROW_NUMBER() OVER (PARTITION BY node_id, checker_tag ORDER BY ` + checked + ` DESC, id DESC) AS rn
	FROM node_deep_checks
	WHERE node_id IN ? AND source = 'direct' AND speed_kbps > 0 AND ` + checked + ` > ?
), latest_path AS (
	SELECT node_id, checker_tag, metadata, checked_at,
	       ROW_NUMBER() OVER (PARTITION BY node_id, checker_tag ORDER BY ` + checked + ` DESC, id DESC) AS rn
	FROM node_deep_checks
	WHERE node_id IN ? AND source = 'direct' AND CASE WHEN json_valid(metadata) THEN json_type(metadata, '$.path_ok') END IN ('true', 'false')
)
SELECT l.node_id, l.checker_tag, l.streaming_result, l.checked_at,
       COALESCE(p.metadata, l.metadata, '{}') AS metadata,
       COALESCE(s.speed_kbps, 0) AS speed_kbps,
       s.checked_at AS speed_checked_at,
       p.checked_at AS path_checked_at
FROM latest l
LEFT JOIN latest_speed s
       ON s.node_id = l.node_id AND s.checker_tag = l.checker_tag AND s.rn = 1
LEFT JOIN latest_path p
       ON p.node_id = l.node_id AND p.checker_tag = l.checker_tag AND p.rn = 1
WHERE l.rn = 1`
	}
	return `
WITH latest AS (
	SELECT DISTINCT ON (node_id, checker_tag)
	       node_id, checker_tag, streaming_result, metadata, checked_at
	FROM node_deep_checks
	WHERE node_id IN ? AND source = 'direct'
	ORDER BY node_id, checker_tag, checked_at DESC, id DESC
), latest_speed AS (
	SELECT DISTINCT ON (node_id, checker_tag)
	       node_id, checker_tag, speed_kbps, checked_at
	FROM node_deep_checks
	WHERE node_id IN ? AND source = 'direct' AND speed_kbps > 0 AND checked_at > ?
	ORDER BY node_id, checker_tag, checked_at DESC, id DESC
), latest_path AS (
	SELECT DISTINCT ON (node_id, checker_tag)
	       node_id, checker_tag, metadata, checked_at
	FROM node_deep_checks
	WHERE node_id IN ? AND source = 'direct'
	  AND CASE WHEN metadata IS JSON THEN jsonb_typeof(metadata::jsonb->'path_ok') END = 'boolean'
	ORDER BY node_id, checker_tag, checked_at DESC, id DESC
)
SELECT l.node_id, l.checker_tag, l.streaming_result, l.checked_at,
       COALESCE(p.metadata, l.metadata, '{}') AS metadata,
       COALESCE(s.speed_kbps, 0) AS speed_kbps,
       s.checked_at AS speed_checked_at,
       p.checked_at AS path_checked_at
FROM latest l
LEFT JOIN latest_speed s
       ON s.node_id = l.node_id AND s.checker_tag = l.checker_tag
LEFT JOIN latest_path p
       ON p.node_id = l.node_id AND p.checker_tag = l.checker_tag`
}

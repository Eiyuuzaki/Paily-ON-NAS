package checker

import "fmt"

func jsonTextExpr(col, field, dialect string) string {
	if dialect == "sqlite" {
		return fmt.Sprintf("CASE WHEN json_valid(%s) THEN json_extract(%s, '$.%s') END", col, col, field)
	}
	return fmt.Sprintf("paily_safe_jsonb(%s)->>'%s'", col, field)
}

func sniExpr(rawCol, dialect string) string {
	return fmt.Sprintf("coalesce(nullif(%s,''), nullif(%s,''), '')",
		jsonTextExpr(rawCol, "servername", dialect),
		jsonTextExpr(rawCol, "sni", dialect),
	)
}

func rawServerExpr(rawCol, serverCol, dialect string) string {
	// nullif like sniExpr: a present-but-empty raw.server must fall
	// back to the server column, not shadow it with '' — otherwise
	// entry-IP joins miss and sibling grouping keys every such node
	// under the same empty backend (R10).
	return fmt.Sprintf("COALESCE(nullif(%s,''), %s)", jsonTextExpr(rawCol, "server", dialect), serverCol)
}

func egressKeyExpr(dialect string) string {
	ipPredicate := `(server ~ '^[0-9]{1,3}(\.[0-9]{1,3}){3}$' OR server LIKE '%:%')`
	if dialect == "sqlite" {
		ipPredicate = `((server GLOB '[0-9]*.[0-9]*.[0-9]*.[0-9]*' AND server NOT GLOB '*[^0-9.]*' AND server NOT GLOB '*..*' AND server NOT GLOB '*.*.*.*.*' AND server NOT GLOB '.*' AND server NOT GLOB '*.') OR server LIKE '%:%')`
	}

	return fmt.Sprintf(`CASE
		WHEN %s <> '' AND %s
		THEN coalesce(nullif(%s,''), nullif(%s,''), server) || '|' || coalesce(region,'')
		ELSE server
	END`,
		sniExpr("raw", dialect),
		ipPredicate,
		jsonTextExpr("raw", "servername", dialect),
		jsonTextExpr("raw", "sni", dialect),
	)
}

func verdictBooleanExpr(metaCol, dialect string) string {
	if dialect == "sqlite" {
		return fmt.Sprintf("CASE WHEN json_valid(%s) THEN json_type(%s, '$.path_ok') IN ('true','false') END", metaCol, metaCol)
	}
	return fmt.Sprintf("jsonb_typeof(paily_safe_jsonb(%s)->'path_ok') = 'boolean'", metaCol)
}

func rotationOrderExpr(dialect string) string {
	if dialect == "sqlite" {
		return "id"
	}
	return "hashtext(id::text || floor(extract(epoch from now()) / 7200)::text)"
}

func idListContainsExpr(listExpr, idExpr, dialect string) string {
	if dialect == "sqlite" {
		return fmt.Sprintf("instr(',' || %s || ',', ',' || %s || ',') > 0", listExpr, idExpr)
	}
	return fmt.Sprintf("strpos(',' || %s || ',', ',' || %s::text || ',') > 0", listExpr, idExpr)
}

func exhaustedDayPredicate(dialect string) string {
	return "EXISTS (SELECT 1 FROM configs d WHERE d.key = 'cf_exhausted_day' AND d.value = ?)"
}

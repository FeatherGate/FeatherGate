package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"
)

// Optional and backward compatible. Each statement commits independently.
// A large existing database must still open for backup or serving even if
// building an index cannot finish inside the startup budget.
func (s *Store) ensureReportIndexes(ctx context.Context) error {
	for _, statement := range []string{
		`CREATE INDEX IF NOT EXISTS idx_request_logs_failure_time ON request_logs(started_at,id) WHERE success=0 AND final_error<>''`,
		`CREATE INDEX IF NOT EXISTS idx_request_logs_model_time ON request_logs(client_model,started_at)`,
	} {
		if _, err := s.db.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

// Only unfinished records among these IDs can still be running. A request
// can finish logging before its deferred EndRequest removes the entry.
func (db requestSnapshot) inflightIDs() []string {
	ids := make([]string, 0, len(db.live))
	for id := range db.live {
		ids = append(ids, id)
	}
	return ids
}

const (
	logsWithTelemetry = ` FROM request_logs l LEFT JOIN request_telemetry t ON t.request_id=l.id`
	logOrder          = ` ORDER BY l.started_at DESC, l.id DESC`
)

type logPage struct {
	clause string
	args   []any
	total  int
}

func (db requestSnapshot) selectLogPage(ctx context.Context, f LogFilter) (logPage, error) {
	var page logPage
	var conditions []string
	add := func(condition string, args ...any) {
		conditions = append(conditions, condition)
		page.args = append(page.args, args...)
	}
	timestamp := time.Time.UnixMilli
	if f.EndExclusive {
		timestamp = ceilUnixMilli
	}
	if f.From != nil {
		add("l.started_at>=?", timestamp(*f.From))
	}
	if f.To != nil {
		if f.EndExclusive {
			add("l.started_at<?", timestamp(*f.To))
		} else {
			add("l.started_at<=?", timestamp(*f.To))
		}
	}
	for col, v := range map[string]*int64{"l.downstream_key_id": f.KeyID, "l.model_group_id": f.GroupID, "l.actual_route_id": f.RouteID, "l.provider_id": f.ProviderID} {
		if v != nil {
			add(col+"=?", *v)
		}
	}
	if f.Success != nil {
		add("l.success=?", boolInt(*f.Success))
	}
	if f.Fallback != nil {
		if *f.Fallback {
			add("l.fallback_count>0")
		} else {
			add("l.fallback_count=0")
		}
	}
	if f.HTTPStatus != nil {
		add("l.http_status=?", *f.HTTPStatus)
	}
	// Match saved names even after a rename or ON DELETE SET NULL. Only
	// route and provider have a missing-name dimension in usage analytics.
	match := func(column, value, missing string) {
		if value == "" {
			return
		}
		if value == missing {
			add("("+column+"=? OR "+column+" IS NULL OR "+column+"='')", value)
		} else {
			add(column+"=?", value)
		}
	}
	match("l.client_model", f.Model, "")
	match("l.source", f.Source, "")
	match("l.downstream_key_name", f.KeyName, "")
	matchName := func(column, value string) {
		switch {
		case !f.DistinctNames:
			match(column, value, usageNoneValue)
		case value == usageNoneValue:
			add("(" + column + " IS NULL OR " + column + "='')")
		default:
			match(column, rawReportName(value), "")
		}
	}
	matchName("l.actual_route_alias", f.RouteAlias)
	matchName("l.provider_name", f.ProviderName)
	match("t.endpoint", f.Endpoint, "unknown")
	match("t.delivery_mode", f.Delivery, "unknown")
	match("t.stream_outcome", f.StreamOutcome, "none")
	// Billing type follows the current route, regardless of its old alias
	// or whether a cost was recorded for this particular request.
	if f.CostType == "none" {
		add("NOT EXISTS(SELECT 1 FROM routes r WHERE r.id=l.actual_route_id AND r.id>0)")
	} else if f.CostType != "" {
		add("l.actual_route_id IN (SELECT id FROM routes WHERE id>0 AND COALESCE(NULLIF(cost_type,''),'unknown')=?)", f.CostType)
	}
	if query := strings.TrimSpace(f.Query); query != "" {
		q := "%" + query + "%"
		add("EXISTS(SELECT 1 FROM request_contents c WHERE c.request_id=l.id AND (c.prompt_json LIKE ? OR c.response_text LIKE ?))", q, q)
	}

	// Bind the live IDs once for count and details, without a placeholder
	// per request. A nonempty final error always wins over membership.
	var live string
	if f.Outcome == requestStateRunning || f.Outcome == requestStateInterrupted || f.FailureKind == "none" || f.FailureKind == "other" {
		ids, err := json.Marshal(db.inflightIDs())
		if err != nil {
			return page, err
		}
		live = string(ids)
	}
	switch f.Outcome {
	case "":
	case "success":
		add("l.success<>0")
	case "failure":
		add("l.success=0 AND l.final_error<>''")
	case requestStateRunning:

		add("l.success=0 AND l.final_error='' AND l.id IN (SELECT value FROM json_each(?))", live)
	case requestStateInterrupted:

		add("l.success=0 AND l.final_error='' AND l.id NOT IN (SELECT value FROM json_each(?))", live)
	default:
		add("0")
	}
	switch f.FailureKind {
	case "":
	case "none":

		add("(l.success<>0 OR (l.final_error='' AND l.id IN (SELECT value FROM json_each(?))))", live)
	case "other":

		add("l.success=0 AND (l.final_error<>'' OR l.id NOT IN (SELECT value FROM json_each(?)))", live)
	default:
		add("l.success=0 AND l.final_error<>''")
	}
	if f.Effort != "" && f.Effort != "unspecified" {
		add("l.reasoning_json IS NOT NULL")
	}

	from := " FROM request_logs l"
	if f.Endpoint != "" || f.Delivery != "" || f.StreamOutcome != "" {
		from = logsWithTelemetry
	}
	if len(conditions) > 0 {
		page.clause = " WHERE " + strings.Join(conditions, " AND ")
	}
	if f.Effort != "" || (f.FailureKind != "" && f.FailureKind != "none") {
		return page.filterAudits(ctx, db, from, f)
	}
	err := db.QueryRowContext(ctx, "SELECT count(*)"+from+page.clause, page.args...).Scan(&page.total)
	page.clause += logOrder + " LIMIT ? OFFSET ?"
	page.args = append(page.args, f.Limit, f.Offset)
	return page, err
}

// Apply the analytics JSON classifiers before counting or paginating. Scan
// only the required columns and retain at most one page of matching IDs.
// The second query fetches full attempts, prompts and responses for that page.
func (page logPage) filterAudits(ctx context.Context, db configDB, from string, f LogFilter) (logPage, error) {
	reasoning, failure := "NULL", "NULL,NULL"
	if f.Effort != "" {
		reasoning = "l.reasoning_json"
	}
	classifyFailure := f.FailureKind != "" && f.FailureKind != "none"
	if classifyFailure {
		failure = "l.final_error,CASE WHEN l.final_error<>'' THEN l.attempts_json END"
	}
	rows, err := db.QueryContext(ctx, "SELECT l.id,"+reasoning+","+failure+from+page.clause+logOrder, page.args...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	ids := make([]string, 0, f.Limit)
	for rows.Next() {
		var id string
		var audit, finalError, attempts sql.NullString
		if err := rows.Scan(&id, &audit, &finalError, &attempts); err != nil {
			return page, err
		}
		if f.Effort != "" && usageEffort(audit.String) != f.Effort {
			continue
		}
		if classifyFailure {
			outcome := "failure"
			if finalError.String == "" {
				outcome = requestStateInterrupted
			}
			if usageFailureKind(outcome, finalError.String, attempts.String) != f.FailureKind {
				continue
			}
		}
		if page.total >= f.Offset && len(ids) < f.Limit {
			ids = append(ids, id)
		}
		page.total++
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	encoded, err := json.Marshal(ids)
	if err != nil {
		return page, err
	}
	page.clause = " WHERE l.id IN (SELECT value FROM json_each(?))" + logOrder
	page.args = []any{string(encoded)}
	return page, nil
}

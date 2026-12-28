package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

const routeHealthSchema = `
CREATE TABLE IF NOT EXISTS route_health_state (
  route_id INTEGER PRIMARY KEY REFERENCES routes(id) ON DELETE CASCADE,
  checked_at INTEGER NOT NULL,
  last_attempt_at INTEGER,
  health TEXT NOT NULL,
  attempts INTEGER NOT NULL,
  successes INTEGER NOT NULL,
  failures INTEGER NOT NULL,
  timeouts INTEGER NOT NULL,
  fallback_hidden_failures INTEGER NOT NULL,
  candidate_failure_at INTEGER
);
CREATE TABLE IF NOT EXISTS route_health_incidents (
  id INTEGER PRIMARY KEY,
  route_id INTEGER NOT NULL,
  provider_name TEXT NOT NULL,
  upstream_model TEXT NOT NULL,
  kind TEXT NOT NULL,
  opened_at INTEGER NOT NULL,
  closed_at INTEGER,
  close_reason TEXT NOT NULL DEFAULT '',
  missing_streak INTEGER NOT NULL,
  attempts INTEGER NOT NULL,
  failures INTEGER NOT NULL,
  timeouts INTEGER NOT NULL,
  fallback_hidden_failures INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_route_health_incidents_open
  ON route_health_incidents(route_id,kind) WHERE closed_at IS NULL;
`

const (
	routeHealthWindow       = 15 * time.Minute
	routeHealthFreshness    = 5 * time.Minute
	routeHealthSnapshotAge  = 3 * time.Minute
	routeHealthRequestLimit = 2500
	routeHealthMinRequests  = 5
	routeHealthAlertLimit   = 100

	routeHealthAttemptFailure = "attempt_failure"
	routeHealthCatalogMissing = "catalog_missing"
)

type routeHealthCounts struct {
	Attempts               int `json:"attempts"`
	Successes              int `json:"successes"`
	Failures               int `json:"failures"`
	Timeouts               int `json:"timeouts"`
	FallbackHiddenFailures int `json:"fallback_hidden_failures"`
}

type routeHealthItem struct {
	RouteID          int64      `json:"route_id"`
	ProviderName     string     `json:"provider_name"`
	UpstreamModel    string     `json:"upstream_model"`
	Enabled          bool       `json:"enabled"`
	CatalogAvailable bool       `json:"catalog_available"`
	MissingStreak    int        `json:"missing_streak"`
	CatalogReason    string     `json:"catalog_reason"`
	Health           string     `json:"health"`
	CheckedAt        *time.Time `json:"checked_at"`
	LastAttemptAt    *time.Time `json:"last_attempt_at"`
	// Set while the gateway is skipping the route after upstream failures.
	CooldownUntil  *time.Time `json:"cooldown_until,omitempty"`
	CooldownReason string     `json:"cooldown_reason,omitempty"`
	routeHealthCounts
}

type routeHealthAlert struct {
	ID                     int64      `json:"id"`
	RouteID                int64      `json:"route_id"`
	ProviderName           string     `json:"provider_name"`
	UpstreamModel          string     `json:"upstream_model"`
	Kind                   string     `json:"kind"`
	OpenedAt               time.Time  `json:"opened_at"`
	ClosedAt               *time.Time `json:"closed_at"`
	RecoveredAt            *time.Time `json:"recovered_at"`
	CloseReason            string     `json:"close_reason"`
	MissingStreak          int        `json:"missing_streak"`
	Attempts               int        `json:"attempts"`
	Failures               int        `json:"failures"`
	Timeouts               int        `json:"timeouts"`
	FallbackHiddenFailures int        `json:"fallback_hidden_failures"`
}

type routeHealthResponse struct {
	Items  []routeHealthItem  `json:"items"`
	Alerts []routeHealthAlert `json:"alerts"`
}

type routeHealthAttemptOutcome uint8

const (
	routeHealthIgnored routeHealthAttemptOutcome = iota
	routeHealthSuccess
	routeHealthFailure
	routeHealthTimeout
)

func classifyRouteHealthAttempt(attempt AttemptLog) routeHealthAttemptOutcome {
	d := attempt.Diagnostics
	if d != nil && (d.ErrorSource == "downstream" || d.ErrorSource == "gateway" || d.ErrorStage == "prepare" ||
		strings.HasPrefix(d.ErrorCode, "downstream_")) {
		return routeHealthIgnored
	}
	if attempt.Status == "success" {
		return routeHealthSuccess
	}
	if attempt.Status != "failed" || attempt.HTTPStatus == 499 {
		return routeHealthIgnored
	}
	if d != nil && d.ErrorSource == "upstream" && strings.HasSuffix(d.ErrorCode, "_timeout") {
		return routeHealthTimeout
	}
	switch attempt.HTTPStatus {
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return routeHealthTimeout
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusTooManyRequests:
		return routeHealthFailure
	}
	if attempt.HTTPStatus >= 500 && attempt.HTTPStatus <= 599 {
		return routeHealthFailure
	}
	// Most 4xx responses reflect the request, even when the provider emitted them.
	if attempt.HTTPStatus >= 400 && attempt.HTTPStatus < 500 {
		return routeHealthIgnored
	}
	if d != nil && d.ErrorSource == "upstream" {
		return routeHealthFailure
	}
	return routeHealthIgnored
}

type routeHealthSample struct {
	routeHealthCounts
	requests         int
	failedRequests   int
	lastAttemptAt    int64
	lastFailureAt    int64
	cleanSuccessesAt []int64
}

// The API reports attempts, but each request contributes at most one vote
// per route so retries within a single request cannot trigger an incident.
func (s *Store) sampleRouteHealth(ctx context.Context, now time.Time) (map[int64]*routeHealthSample, error) {
	at := now.UnixMilli()
	rows, err := s.db.QueryContext(ctx, `
SELECT started_at,duration_ms,success,attempts_json FROM (
 SELECT started_at,duration_ms,success,attempts_json FROM request_logs
 WHERE started_at BETWEEN ? AND ?
 ORDER BY started_at DESC,id DESC LIMIT ?
) WHERE attempts_json NOT IN ('[]','null')`, now.Add(-routeHealthWindow).UnixMilli(), at, routeHealthRequestLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	samples := make(map[int64]*routeHealthSample)
	for rows.Next() {
		var startedAt, duration int64
		var requestSucceeded bool
		var raw string
		if err := rows.Scan(&startedAt, &duration, &requestSucceeded, &raw); err != nil {
			return nil, err
		}
		var attempts []AttemptLog
		if json.Unmarshal([]byte(raw), &attempts) != nil {
			continue
		}
		// Historical attempt logs lack absolute timestamps. Use the containing
		// request's completion time as the observation time for its attempts.
		observedAt := startedAt + min(max(duration, 0), at-startedAt)
		requestOutcomes := make(map[int64]routeHealthAttemptOutcome)
		for _, attempt := range attempts {
			outcome := classifyRouteHealthAttempt(attempt)
			if attempt.RouteID <= 0 || outcome == routeHealthIgnored {
				continue
			}
			sample := samples[attempt.RouteID]
			if sample == nil {
				sample = &routeHealthSample{}
				samples[attempt.RouteID] = sample
			}
			requestOutcomes[attempt.RouteID] = max(requestOutcomes[attempt.RouteID], outcome)
			sample.lastAttemptAt = max(sample.lastAttemptAt, observedAt)
			sample.Attempts++
			if outcome == routeHealthSuccess {
				sample.Successes++
				continue
			}
			sample.Failures++
			sample.lastFailureAt = max(sample.lastFailureAt, observedAt)
			if outcome == routeHealthTimeout {
				sample.Timeouts++
			}
			if requestSucceeded {
				sample.FallbackHiddenFailures++
			}
		}
		for id, outcome := range requestOutcomes {
			sample := samples[id]
			sample.requests++
			if outcome == routeHealthSuccess {
				sample.cleanSuccessesAt = append(sample.cleanSuccessesAt, observedAt)
			} else {
				sample.failedRequests++
			}
		}
	}
	return samples, rows.Err()
}

const routeHealthCatalogQuery = `
SELECT r.id,p.name,pm.upstream_model,r.enabled,r.available,pm.missing_streak,
       h.checked_at,h.last_attempt_at,COALESCE(h.health,'unknown'),
       COALESCE(h.attempts,0),COALESCE(h.successes,0),COALESCE(h.failures,0),
       COALESCE(h.timeouts,0),COALESCE(h.fallback_hidden_failures,0),h.candidate_failure_at,
       a.opened_at, c.id IS NOT NULL
FROM routes r
JOIN provider_models pm ON pm.id=r.provider_model_id
JOIN providers p ON p.id=pm.provider_id
LEFT JOIN route_health_state h ON h.route_id=r.id
LEFT JOIN route_health_incidents a ON a.route_id=r.id AND a.kind='attempt_failure' AND a.closed_at IS NULL
LEFT JOIN route_health_incidents c ON c.route_id=r.id AND c.kind='catalog_missing' AND c.closed_at IS NULL
ORDER BY r.id`

type routeHealthCatalogRow struct {
	routeHealthItem
	candidateFailureAt  sql.NullInt64
	incidentOpenedAt    sql.NullInt64
	catalogIncidentOpen bool
}

type routeHealthQuerier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func readRouteHealthCatalog(ctx context.Context, q routeHealthQuerier) ([]routeHealthCatalogRow, error) {
	rows, err := q.QueryContext(ctx, routeHealthCatalogQuery)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]routeHealthCatalogRow, 0)
	for rows.Next() {
		var row routeHealthCatalogRow
		var checkedAt, lastAttemptAt sql.NullInt64
		if err := rows.Scan(&row.RouteID, &row.ProviderName, &row.UpstreamModel, &row.Enabled, &row.CatalogAvailable, &row.MissingStreak,
			&checkedAt, &lastAttemptAt, &row.Health, &row.Attempts, &row.Successes, &row.Failures, &row.Timeouts, &row.FallbackHiddenFailures,
			&row.candidateFailureAt, &row.incidentOpenedAt, &row.catalogIncidentOpen); err != nil {
			return nil, err
		}
		row.CheckedAt, row.LastAttemptAt = nullableTime(checkedAt), nullableTime(lastAttemptAt)
		switch {
		case row.MissingStreak > 0:
			row.CatalogReason = "missing_from_catalog"
		case row.CatalogAvailable:
			row.CatalogReason = "available"
		default:
			row.CatalogReason = "unavailable"
		}
		items = append(items, row)
	}
	return items, rows.Err()
}

func openRouteHealthIncident(ctx context.Context, tx *sql.Tx, item routeHealthItem, kind string, at int64) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO route_health_incidents(route_id,provider_name,upstream_model,kind,opened_at,missing_streak,attempts,failures,timeouts,fallback_hidden_failures)
VALUES(?,?,?,?,?,?,?,?,?,?) ON CONFLICT(route_id,kind) WHERE closed_at IS NULL DO NOTHING`,
		item.RouteID, item.ProviderName, item.UpstreamModel, kind, at, item.MissingStreak, item.Attempts, item.Failures, item.Timeouts, item.FallbackHiddenFailures)
	return err
}

func closeRouteHealthIncident(ctx context.Context, tx *sql.Tx, routeID int64, kind, reason string, at int64) error {
	_, err := tx.ExecContext(ctx, `
UPDATE route_health_incidents SET closed_at=?,close_reason=?
WHERE route_id=? AND kind=? AND closed_at IS NULL`, at, reason, routeID, kind)
	return err
}

func updateRouteHealthIncidents(ctx context.Context, tx *sql.Tx, row routeHealthCatalogRow, sample *routeHealthSample, severe bool, now time.Time) (any, error) {
	at := now.UnixMilli()
	if !row.Enabled {
		if !row.incidentOpenedAt.Valid && !row.catalogIncidentOpen {
			return nil, nil
		}
		_, err := tx.ExecContext(ctx, `UPDATE route_health_incidents SET closed_at=?,close_reason='route_disabled' WHERE route_id=? AND closed_at IS NULL`, at, row.RouteID)
		return nil, err
	}
	if !row.CatalogAvailable && row.MissingStreak >= 3 && !row.catalogIncidentOpen {
		if err := openRouteHealthIncident(ctx, tx, row.routeHealthItem, routeHealthCatalogMissing, at); err != nil {
			return nil, err
		}
	} else if row.CatalogAvailable && row.catalogIncidentOpen {
		if err := closeRouteHealthIncident(ctx, tx, row.RouteID, routeHealthCatalogMissing, "recovered", at); err != nil {
			return nil, err
		}
	}
	if row.incidentOpenedAt.Valid {
		if row.Health == "healthy" {
			after := max(row.incidentOpenedAt.Int64, sample.lastFailureAt)
			successes := 0
			for _, completedAt := range sample.cleanSuccessesAt {
				if completedAt > after {
					successes++
				}
			}
			if successes >= 3 {
				return nil, closeRouteHealthIncident(ctx, tx, row.RouteID, routeHealthAttemptFailure, "recovered", at)
			}
		}
		return nil, nil
	}
	if !severe || !row.CatalogAvailable {
		return nil, nil
	}
	if row.candidateFailureAt.Valid && row.CheckedAt != nil && now.Sub(*row.CheckedAt) <= routeHealthSnapshotAge {
		// The second qualifying observation needs a new failed request.
		if sample.lastFailureAt > row.candidateFailureAt.Int64 {
			return nil, openRouteHealthIncident(ctx, tx, row.routeHealthItem, routeHealthAttemptFailure, at)
		}
		return row.candidateFailureAt.Int64, nil
	}
	return sample.lastFailureAt, nil
}

func (s *Store) refreshRouteHealth(ctx context.Context, now time.Time) error {
	samples, err := s.sampleRouteHealth(ctx, now)
	if err != nil {
		return err
	}
	// Parse the bounded log sample before starting the write transaction.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	catalog, err := readRouteHealthCatalog(ctx, tx)
	if err != nil {
		return err
	}
	at, fresh := now.UnixMilli(), now.Add(-routeHealthFreshness).UnixMilli()
	for _, row := range catalog {
		if row.CheckedAt != nil && row.CheckedAt.UnixMilli() >= at {
			continue
		}
		hadAttempts := row.Attempts > 0
		sample := samples[row.RouteID]
		if sample == nil {
			sample = &routeHealthSample{}
		}
		row.routeHealthCounts = sample.routeHealthCounts
		row.Health = "unknown"
		severe := false
		if sample.requests >= routeHealthMinRequests && sample.lastAttemptAt >= fresh {
			if sample.failedRequests*5 <= sample.requests {
				row.Health = "healthy"
			} else {
				row.Health = "degraded"
				severe = sample.failedRequests*5 >= sample.requests*3 && sample.lastFailureAt >= fresh
			}
		}
		candidate, err := updateRouteHealthIncidents(ctx, tx, row, sample, severe, now)
		if err != nil {
			return err
		}
		if sample.Attempts == 0 && !hadAttempts {
			continue
		}
		var lastAttempt any
		if row.LastAttemptAt != nil {
			lastAttempt = row.LastAttemptAt.UnixMilli()
		}
		if sample.lastAttemptAt > 0 && (row.LastAttemptAt == nil || sample.lastAttemptAt > row.LastAttemptAt.UnixMilli()) {
			lastAttempt = sample.lastAttemptAt
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO route_health_state(route_id,checked_at,last_attempt_at,health,attempts,successes,failures,timeouts,fallback_hidden_failures,candidate_failure_at)
VALUES(?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(route_id) DO UPDATE SET checked_at=excluded.checked_at,last_attempt_at=excluded.last_attempt_at,
 health=excluded.health,attempts=excluded.attempts,successes=excluded.successes,failures=excluded.failures,
 timeouts=excluded.timeouts,fallback_hidden_failures=excluded.fallback_hidden_failures,candidate_failure_at=excluded.candidate_failure_at`,
			row.RouteID, at, lastAttempt, row.Health, row.Attempts, row.Successes, row.Failures, row.Timeouts, row.FallbackHiddenFailures, candidate); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE route_health_incidents SET closed_at=?,close_reason='route_removed'
WHERE closed_at IS NULL AND NOT EXISTS(SELECT 1 FROM routes WHERE routes.id=route_health_incidents.route_id)`, at); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) routeHealth(ctx context.Context, now time.Time) (routeHealthResponse, error) {
	response := routeHealthResponse{Items: []routeHealthItem{}, Alerts: []routeHealthAlert{}}
	catalog, err := readRouteHealthCatalog(ctx, s.db)
	if err != nil {
		return response, err
	}
	for _, row := range catalog {
		if row.CheckedAt == nil || now.Sub(*row.CheckedAt) > routeHealthSnapshotAge ||
			row.LastAttemptAt == nil || now.Sub(*row.LastAttemptAt) > routeHealthFreshness {
			row.Health = "unknown"
		}
		response.Items = append(response.Items, row.routeHealthItem)
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT id,route_id,provider_name,upstream_model,kind,opened_at,closed_at,close_reason,missing_streak,
       attempts,failures,timeouts,fallback_hidden_failures
FROM route_health_incidents ORDER BY closed_at IS NULL DESC,COALESCE(closed_at,opened_at) DESC,id DESC LIMIT ?`, routeHealthAlertLimit)
	if err != nil {
		return response, err
	}
	defer rows.Close()
	for rows.Next() {
		var alert routeHealthAlert
		var openedAt int64
		var closedAt sql.NullInt64
		if err := rows.Scan(&alert.ID, &alert.RouteID, &alert.ProviderName, &alert.UpstreamModel, &alert.Kind, &openedAt, &closedAt, &alert.CloseReason,
			&alert.MissingStreak, &alert.Attempts, &alert.Failures, &alert.Timeouts, &alert.FallbackHiddenFailures); err != nil {
			return response, err
		}
		alert.OpenedAt, alert.ClosedAt = timeFromMS(openedAt), nullableTime(closedAt)
		if alert.CloseReason == "recovered" {
			alert.RecoveredAt = alert.ClosedAt
		}
		response.Alerts = append(response.Alerts, alert)
	}
	return response, rows.Err()
}

func (s *Server) adminRouteHealth(w http.ResponseWriter, r *http.Request) {
	response, err := s.store.routeHealth(r.Context(), time.Now())
	if err != nil {
		writeAPIError(w, err)
		return
	}
	cooling := s.gateway.cooldowns.snapshot()
	for i := range response.Items {
		if state, ok := cooling[response.Items[i].RouteID]; ok {
			response.Items[i].CooldownUntil, response.Items[i].CooldownReason = new(state.Until.UTC()), state.Reason
		}
	}
	writeJSON(w, http.StatusOK, response)
}

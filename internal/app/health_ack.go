package app

import (
	"context"
	"database/sql"
	"net/http"
	"time"
)

const healthAcknowledgementSchema = `
CREATE TABLE IF NOT EXISTS route_health_acknowledgements (
  incident_id INTEGER PRIMARY KEY REFERENCES route_health_incidents(id) ON DELETE CASCADE,
  acknowledged_at INTEGER NOT NULL,
  missing_streak INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS provider_health_acknowledgements (
  provider_id INTEGER PRIMARY KEY REFERENCES providers(id) ON DELETE CASCADE,
  run_id INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS route_health_catalog_baselines (
  route_id INTEGER PRIMARY KEY REFERENCES routes(id) ON DELETE CASCADE,
  missing_streak INTEGER NOT NULL
);
-- A model can return and disappear between health refreshes. Handle every
-- source of availability (discovery, detail, manual entry or import) at once.
CREATE TRIGGER IF NOT EXISTS route_health_catalog_returned
AFTER UPDATE OF available ON routes WHEN OLD.available=0 AND NEW.available=1
BEGIN
  UPDATE route_health_incidents SET closed_at=MAX(NEW.updated_at,opened_at),close_reason='recovered'
    WHERE route_id=NEW.id AND kind='catalog_missing' AND closed_at IS NULL;
  DELETE FROM route_health_catalog_baselines WHERE route_id=NEW.id;
END;
CREATE INDEX IF NOT EXISTS idx_model_sync_runs_provider_id ON model_sync_runs(provider_id,id);
CREATE INDEX IF NOT EXISTS idx_route_health_incidents_closed
  ON route_health_incidents(closed_at) WHERE closed_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_route_health_attempt_cutoff
  ON route_health_incidents(route_id,closed_at) WHERE kind='attempt_failure' AND closed_at IS NOT NULL;
`

type providerHealthAlert struct {
	ProviderID    int64  `json:"provider_id"`
	ProviderName  string `json:"provider_name"`
	LastSyncError string `json:"last_sync_error"`
	AckToken      string `json:"ack_token"`
}

type healthAcknowledgement struct {
	Kind     string `json:"kind"`
	ID       int64  `json:"id"`
	AckToken string `json:"ack_token"`
}

// The version and visibility predicates are shared by GET and the conditional
// INSERT. A delayed click can never acknowledge a later incident or sync run.
const routeAckToken = `printf('route:%d:%d',i.id,i.opened_at)`
const activeRouteAlert = `
WHERE i.closed_at IS NULL
  AND NOT EXISTS (SELECT 1 FROM route_health_acknowledgements k WHERE k.incident_id=i.id)
  AND EXISTS (SELECT 1 FROM routes r WHERE r.id=i.route_id AND r.enabled
              AND (i.kind<>'catalog_missing' OR NOT r.available))`

const providerAckToken = `printf('provider:%d:%d',provider_id,run_id)`

// Once acknowledged, require two consecutive failed runs newer than the
// acknowledgement. A successful sync restarts that count.
// A legacy provider can have an error without a recorded run (version zero).
const activeProviderAlerts = `
SELECT p.id AS provider_id,p.name,p.last_sync_error,
       COALESCE((SELECT MAX(id) FROM model_sync_runs WHERE provider_id=p.id),0) AS run_id
FROM providers p LEFT JOIN provider_health_acknowledgements k ON k.provider_id=p.id
WHERE trim(p.last_sync_error)<>''
  AND (k.provider_id IS NULL OR 2=(
    SELECT COUNT(*) FROM (
      SELECT status FROM model_sync_runs WHERE provider_id=p.id AND id>k.run_id ORDER BY id DESC LIMIT 2
    ) WHERE status='failed'
  ))`

func (s *Store) providerHealthAlerts(ctx context.Context) ([]providerHealthAlert, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT provider_id,name,last_sync_error,`+providerAckToken+
		` FROM (`+activeProviderAlerts+`) ORDER BY provider_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	alerts := []providerHealthAlert{}
	for rows.Next() {
		var alert providerHealthAlert
		if err := rows.Scan(&alert.ProviderID, &alert.ProviderName, &alert.LastSyncError, &alert.AckToken); err != nil {
			return nil, err
		}
		alerts = append(alerts, alert)
	}
	return alerts, rows.Err()
}

func (s *Store) acknowledgeHealth(ctx context.Context, in healthAcknowledgement, now time.Time) error {
	var result sql.Result
	var err error
	switch in.Kind {
	case "route":
		result, err = s.db.ExecContext(ctx, `
INSERT INTO route_health_acknowledgements(incident_id,acknowledged_at,missing_streak)
SELECT i.id,?,pm.missing_streak FROM route_health_incidents i
JOIN routes r ON r.id=i.route_id JOIN provider_models pm ON pm.id=r.provider_model_id
`+activeRouteAlert+` AND i.id=? AND `+routeAckToken+`=?`, now.UnixMilli(), in.ID, in.AckToken)
	case "provider":
		result, err = s.db.ExecContext(ctx, `
INSERT INTO provider_health_acknowledgements(provider_id,run_id)
SELECT provider_id,run_id FROM (`+activeProviderAlerts+`) WHERE provider_id=? AND `+providerAckToken+`=?
ON CONFLICT(provider_id) DO UPDATE SET run_id=excluded.run_id`, in.ID, in.AckToken)
	default:
		return &APIError{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: "invalid_alert_kind", Message: "invalid health alert kind"}
	}
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err == nil && affected == 0 {
		return &APIError{Status: http.StatusConflict, Type: "invalid_request_error", Code: "health_alert_changed", Message: "health alert changed; refresh and try again"}
	}
	return err
}

func (s *Server) adminAcknowledgeHealth(w http.ResponseWriter, r *http.Request) {
	var in healthAcknowledgement
	if !decodeJSON(w, r, &in, 4<<10) {
		return
	}
	if in.ID <= 0 || in.AckToken == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "expected a positive id and an ack_token"})
		return
	}
	if err := s.store.acknowledgeHealth(r.Context(), in, time.Now()); err != nil {
		writeAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

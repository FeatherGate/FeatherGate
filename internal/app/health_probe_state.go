package app

import (
	"context"
	"database/sql"
	"net/http"
	"time"
)

// Only verification data lives here. No request_logs, prompts, credentials or
// downstream key IDs. Each reservation is durable before touching the network.
const probeSchema = `
CREATE TABLE IF NOT EXISTS health_probe_evidence (
    route_id INTEGER PRIMARY KEY REFERENCES routes(id) ON DELETE CASCADE,
    generation INTEGER NOT NULL,
    last_at INTEGER NOT NULL DEFAULT 0,
    mode TEXT NOT NULL
);
-- An older binary can serve the same file on rollback. A current
-- FinishRequest consumes its own marker in the log transaction. An older
-- one leaves at most one marker. On upgrade, require fresh evidence.
CREATE TABLE IF NOT EXISTS health_probe_gap (
    singleton INTEGER PRIMARY KEY CHECK(singleton=1),
    request_id TEXT NOT NULL
);
CREATE TRIGGER IF NOT EXISTS health_probe_legacy_completion
AFTER UPDATE OF attempts_json ON request_logs
WHEN (NEW.success=0 OR NEW.fallback_count>0) AND NEW.attempts_json NOT IN ('[]','null','')
BEGIN
    INSERT OR IGNORE INTO health_probe_gap VALUES(1,NEW.id);
END;
UPDATE health_probe_evidence SET generation=generation+1,mode='other',last_at=max(last_at,unixepoch()*1000)
WHERE EXISTS(SELECT 1 FROM health_probe_gap);
-- Old logs do not encode modality. Even a single unsampled old failure
-- can join a new candidate. Cover the same bounded window on upgrade.
WITH recent AS (
  SELECT started_at+max(duration_ms,0) AS observed,attempts_json FROM request_logs
  WHERE started_at >= (unixepoch()-900)*1000
  ORDER BY started_at DESC,id DESC LIMIT 2500
), previous AS (
  SELECT observed,CASE WHEN entry.type='object' THEN entry.value ELSE '{}' END AS item
  FROM recent JOIN json_each(CASE WHEN json_valid(attempts_json) THEN attempts_json ELSE '[]' END) entry
)
INSERT OR IGNORE INTO health_probe_evidence(route_id,generation,mode,last_at)
 SELECT r.id,1,'other',MAX(observed) FROM previous JOIN routes r ON r.id=json_extract(item,'$.route_id')
 WHERE json_extract(item,'$.status')='failed' GROUP BY r.id;
-- A pre-upgrade incident or candidate has no reliable input modality.
INSERT OR IGNORE INTO health_probe_evidence(route_id,generation,mode,last_at)
 SELECT r.id,1,'other',COALESCE(h.last_attempt_at,0) FROM routes r
 LEFT JOIN route_health_state h ON h.route_id=r.id
 WHERE h.candidate_failure_at IS NOT NULL OR EXISTS(SELECT 1 FROM route_health_incidents i
 WHERE i.route_id=r.id AND i.closed_at IS NULL AND i.kind='attempt_failure');
DELETE FROM health_probe_gap;
CREATE TABLE IF NOT EXISTS health_probe_backoff (
    provider_id INTEGER PRIMARY KEY REFERENCES providers(id) ON DELETE CASCADE,
    rejected INTEGER NOT NULL,
    retry_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS health_probe_runs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    dispatched INTEGER NOT NULL DEFAULT 0,
    incident_id INTEGER REFERENCES route_health_incidents(id) ON DELETE SET NULL,
    started_at INTEGER NOT NULL,
    day TEXT NOT NULL,
    provider_id INTEGER NOT NULL,
    charged INTEGER NOT NULL DEFAULT 1,
    kind TEXT NOT NULL,
    status TEXT NOT NULL,
    http_status INTEGER NOT NULL DEFAULT 0,
    tokens INTEGER NOT NULL DEFAULT 0,
    cost_nano INTEGER,
    generation INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_health_probe_recent ON health_probe_runs(started_at);
CREATE INDEX IF NOT EXISTS idx_health_probe_runs_incident ON health_probe_runs(incident_id,id);
CREATE INDEX IF NOT EXISTS idx_health_probe_runs_day ON health_probe_runs(day);
CREATE TRIGGER IF NOT EXISTS health_probe_capabilities_changed
AFTER UPDATE OF cap_chat_override,cap_stream_override,cap_input_text_override,cap_output_text_override,enabled ON routes
WHEN OLD.cap_chat_override IS NOT NEW.cap_chat_override OR OLD.cap_stream_override IS NOT NEW.cap_stream_override
  OR OLD.cap_input_text_override IS NOT NEW.cap_input_text_override OR OLD.cap_output_text_override IS NOT NEW.cap_output_text_override
  OR OLD.enabled<>NEW.enabled
BEGIN
    UPDATE health_probe_evidence SET generation=generation+1 WHERE route_id=NEW.id;
END;
CREATE TRIGGER IF NOT EXISTS route_health_new_model
AFTER UPDATE OF provider_model_id ON routes WHEN NEW.provider_model_id<>OLD.provider_model_id
BEGIN
    UPDATE route_health_incidents SET closed_at=MAX(opened_at,NEW.updated_at),close_reason='route_changed' WHERE route_id=NEW.id AND closed_at IS NULL;
    DELETE FROM route_health_catalog_baselines WHERE route_id=NEW.id;
    DELETE FROM route_health_state WHERE route_id=NEW.id;
    DELETE FROM health_probe_evidence WHERE route_id=NEW.id;
END;
-- A new server or credential needs fresh evidence. Keep spent attempts.
CREATE TRIGGER IF NOT EXISTS health_probe_provider_change
AFTER UPDATE OF base_url,api_key,protocol,model_owner ON providers
WHEN OLD.base_url<>NEW.base_url OR OLD.api_key<>NEW.api_key OR OLD.protocol<>NEW.protocol OR OLD.model_owner<>NEW.model_owner
BEGIN
    DELETE FROM health_probe_backoff WHERE provider_id=NEW.id AND
      (OLD.base_url<>NEW.base_url OR OLD.api_key<>NEW.api_key OR OLD.protocol<>NEW.protocol);
    UPDATE health_probe_runs SET status='stale',http_status=0
    WHERE status<>'reserved' AND incident_id IN (
      SELECT i.id FROM route_health_incidents i JOIN routes r ON r.id=i.route_id
      JOIN provider_models pm ON pm.id=r.provider_model_id
      WHERE i.closed_at IS NULL AND pm.provider_id=NEW.id
    );
    UPDATE health_probe_evidence SET generation=generation+1,mode='other'
    WHERE route_id IN (SELECT r.id FROM routes r JOIN provider_models pm ON pm.id=r.provider_model_id WHERE pm.provider_id=NEW.id);
END;
`

const (
	probeCatalogKind = "catalog"
	probeTextKind    = "text"
	probeStreamKind  = "stream"
)

type healthProbeUsage struct {
	Day         string `json:"day"`
	Attempts    int    `json:"attempts"`
	Catalog     int    `json:"catalog"`
	Text        int    `json:"text"`
	Tokens      int64  `json:"tokens"`
	CostNano    int64  `json:"cost_nano"`
	UnknownCost int    `json:"unknown_cost"`
}

func probeUsage(ctx context.Context, db configDB, day string) (healthProbeUsage, error) {
	u := healthProbeUsage{Day: day}
	err := db.QueryRowContext(ctx, `
 SELECT COUNT(*),COUNT(*) FILTER(WHERE kind='catalog'),COUNT(*) FILTER(WHERE kind!='catalog'),
 COALESCE(SUM(tokens),0),COALESCE(SUM(cost_nano),0),COUNT(*) FILTER(WHERE kind!='catalog' AND cost_nano IS NULL)
 FROM health_probe_runs WHERE day=? AND charged=1`, day).Scan(&u.Attempts, &u.Catalog, &u.Text, &u.Tokens, &u.CostNano, &u.UnknownCost)
	return u, err
}

func (s *Server) adminHealthProbeUsage(w http.ResponseWriter, r *http.Request) {
	u, err := probeUsage(r.Context(), s.store.db, time.Now().In(s.store.shanghai).Format(time.DateOnly))
	if err != nil {
		writeAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, u)
}

// Reconcile in the same write transaction as the normal health pass. No
// intervening failed request or endpoint change may separate these successes.
func closeVerifiedIncident(ctx context.Context, tx *sql.Tx, row routeHealthCatalogRow, at int64) error {
	if !row.Enabled || !row.CatalogAvailable || !row.incidentOpenedAt.Valid || row.acknowledgedAt.Valid {
		return nil
	}
	var ok int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM (
    SELECT r.status,r.kind,r.generation FROM health_probe_runs r WHERE r.incident_id=(
     SELECT id FROM route_health_incidents WHERE route_id=? AND kind='attempt_failure' AND closed_at IS NULL
    ) ORDER BY r.id DESC LIMIT 2
 ) r JOIN health_probe_evidence e ON e.route_id=?
 JOIN routes route ON route.id=e.route_id JOIN provider_models pm ON pm.id=route.provider_model_id
 WHERE COALESCE(route.cap_chat_override,pm.cap_chat)<>'unsupported'
 AND COALESCE(route.cap_input_text_override,pm.cap_input_text)<>'unsupported'
 AND COALESCE(route.cap_output_text_override,pm.cap_output_text)<>'unsupported'
 AND (r.kind<>'stream' OR COALESCE(route.cap_stream_override,pm.cap_stream)<>'unsupported')
 AND r.status='ok' AND r.kind IN ('text','stream') AND r.kind=e.mode AND r.generation=e.generation`, row.RouteID, row.RouteID).Scan(&ok)
	if err != nil || ok != 2 {
		return err
	}
	return closeRouteHealthIncident(ctx, tx, row.RouteID, routeHealthAttemptFailure, "recovered", at)
}

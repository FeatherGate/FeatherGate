package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

type healthProbeInfo struct {
	Attempts   int        `json:"attempts"`
	Limit      int        `json:"limit"`
	Kind       string     `json:"kind,omitempty"`
	NextKind   string     `json:"next_kind,omitempty"`
	Status     string     `json:"status,omitempty"`
	HTTPStatus int        `json:"http_status,omitempty"`
	LastAt     *time.Time `json:"last_at,omitempty"`
	NextAt     *time.Time `json:"next_at,omitempty"`
	Phase      string     `json:"phase"`
}

type probePlan struct {
	healthProbeInfo
	policy                                                healthProbeSettings
	incidentID, routeID, providerID, openedAt, generation int64
	lastGeneration, lastMS, retryMS, streak               int64
	problem, mode, model                                  string
	available, unsupported, providerRejected              bool
}

func probeDelay(attempts int) time.Duration {
	intervals := [...]time.Duration{5 * time.Minute, 15 * time.Minute, 30 * time.Minute, time.Hour, 3 * time.Hour}
	return intervals[min(attempts, len(intervals)-1)]
}

func (p *probePlan) plan(policy healthProbeSettings, used int, now time.Time, cooling map[int64]routeCooldownState) {
	p.policy = policy
	p.Limit = policy.IncidentLimit
	if p.lastMS > 0 {
		v := timeFromMS(p.lastMS)
		p.LastAt = &v
	}
	if p.Status == "reserved" {
		if p.lastMS > now.Add(-time.Minute).UnixMilli() {
			p.Phase = "checking"
			return
		}
		// Interrupted runs already consumed an attempt. Never immediately replay.
		p.Status = "incomplete"
	}
	if !policy.CatalogEnabled && !policy.TextEnabled {
		p.Phase = "disabled"
		return
	}
	if p.Attempts >= p.Limit {
		p.Phase = "exhausted"
		return
	}
	if (p.Status != "stale" && (p.HTTPStatus == 401 || p.HTTPStatus == 403 || p.HTTPStatus == 402)) || p.mode == "credentials" || p.providerRejected {
		p.Phase = "manual"
		return
	}
	if p.problem == routeHealthCatalogMissing {
		if !policy.CatalogEnabled {
			p.Phase = "disabled"
			return
		}
		p.NextKind = probeCatalogKind
	} else {
		if !p.available {
			p.Phase = "waiting"
			return
		}
		if p.mode != probeTextKind && p.mode != probeStreamKind {
			p.Phase = "manual"
			return
		}
		canText := policy.TextEnabled
		// Verify visibility first when both switches are enabled. A positive GET
		// alone can never clear a failed inference. Avoid repeating that GET.
		switch {
		case canText && (p.Attempts > 0 || !policy.CatalogEnabled):
			if p.unsupported {
				p.Phase = "manual"
				return
			}
			p.NextKind = p.mode
		case policy.CatalogEnabled && !(p.Kind == probeCatalogKind && p.Status == "ok") && (p.Kind == "" || p.Kind == probeCatalogKind || p.Status == "stale"):
			p.NextKind = probeCatalogKind
		default:
			p.Phase = "waiting"
			return
		}
	}
	if used >= policy.DailyLimit {
		p.Phase = "daily_limit"
		return
	}
	next := timeFromMS(max(p.openedAt, p.lastMS)).Add(probeDelay(p.Attempts))
	next = maxTime(next, timeFromMS(p.retryMS))
	p.Phase = "scheduled"
	if p.Kind == p.NextKind && p.Status == "ok" && p.Kind != probeCatalogKind && p.lastGeneration == p.generation {
		p.Phase = "confirming"
	}
	if state, ok := cooling[p.routeID]; ok && state.Until.After(now) {
		next = maxTime(next, state.Until)
		p.Phase = "cooldown"
	}
	p.NextAt = &next
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func (s *Server) healthProbePlans(ctx context.Context, db configDB, now time.Time) ([]probePlan, error) {
	policy, err := readHealthProbeSettings(ctx, db)
	if err != nil {
		return nil, err
	}
	usage, err := probeUsage(ctx, db, now.In(s.store.shanghai).Format(time.DateOnly))
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `
 SELECT i.id,i.route_id,i.opened_at,i.kind,pm.provider_id,pm.upstream_model,pm.missing_streak,r.available,
        COALESCE(e.mode,''),COALESCE(e.generation,0),
        (COALESCE(r.cap_chat_override,pm.cap_chat)='unsupported' OR COALESCE(r.cap_input_text_override,pm.cap_input_text)='unsupported'
         OR COALESCE(r.cap_output_text_override,pm.cap_output_text)='unsupported'
         OR (COALESCE(e.mode,'')='stream' AND COALESCE(r.cap_stream_override,pm.cap_stream)='unsupported')),
        COALESCE(l.generation,0),COALESCE(l.started_at,0),COALESCE(l.kind,''),COALESCE(l.status,''),COALESCE(l.http_status,0),COALESCE(b.retry_at,0),COALESCE(b.rejected,0),
        (SELECT COUNT(*) FROM health_probe_runs k WHERE k.incident_id=i.id)
 FROM route_health_incidents i JOIN routes r ON r.id=i.route_id
 JOIN provider_models pm ON pm.id=r.provider_model_id
 JOIN providers p ON p.id=pm.provider_id
 LEFT JOIN health_probe_evidence e ON e.route_id=i.route_id
 LEFT JOIN health_probe_backoff b ON b.provider_id=pm.provider_id
 LEFT JOIN health_probe_runs l ON l.id=(SELECT MAX(id) FROM health_probe_runs WHERE incident_id=i.id)
 `+activeRouteAlert+`
 AND p.status='ready' AND length(p.api_key)>0 AND i.upstream_model=pm.upstream_model
 ORDER BY COALESCE(l.started_at,i.opened_at),i.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cooling := s.gateway.cooldowns.snapshot()
	var plans []probePlan
	for rows.Next() {
		var p probePlan
		if err := rows.Scan(&p.incidentID, &p.routeID, &p.openedAt, &p.problem, &p.providerID, &p.model, &p.streak, &p.available, &p.mode, &p.generation, &p.unsupported,
			&p.lastGeneration, &p.lastMS, &p.Kind, &p.Status, &p.HTTPStatus, &p.retryMS, &p.providerRejected, &p.Attempts); err != nil {
			return nil, err
		}
		p.plan(policy, usage.Attempts, now, cooling)
		plans = append(plans, p)
	}
	return plans, rows.Err()
}

func probeTarget(ctx context.Context, db configDB, id int64) (Route, Provider, error) {
	route, err := scanRoute(db.QueryRowContext(ctx, routeSelect+" WHERE r.id=?", id))
	if err != nil {
		return Route{}, Provider{}, err
	}
	p, err := scanProvider(db.QueryRowContext(ctx, "SELECT "+providerColumns+" FROM providers WHERE id=?", route.ProviderID))
	return route, p, err
}

func probeRevision(r Route, p Provider) string {
	return configToken([]any{r.editToken(), p.editToken(), r.Available, r.UpstreamModel, r.Capabilities, r.MaxOutputTokens})
}

type probeReservation struct {
	plan   probePlan
	run    int64
	target string
}

type probeBatch struct {
	provider Provider
	route    Route
	jobs     []probeReservation
}

// SQLite transactions use BEGIN IMMEDIATE. One reservation per incident and
// one global charge per actual request, even for coalesced directory checks.
func (s *Server) reserveProbes(ctx context.Context, now time.Time) (probeBatch, error) {
	var batch probeBatch
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		return batch, err
	}
	defer tx.Rollback()
	var recent int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM health_probe_runs WHERE started_at>?)`, now.Add(-time.Minute).UnixMilli()).Scan(&recent); err != nil || recent != 0 {
		return batch, err
	}
	plans, err := s.healthProbePlans(ctx, tx, now)
	if err != nil {
		return batch, err
	}
	day := now.In(s.store.shanghai).Format(time.DateOnly)
	for _, p := range plans {
		if p.NextAt == nil || p.NextAt.After(now) {
			continue
		}
		if len(batch.jobs) > 0 && (p.providerID != batch.provider.ID || p.NextKind != probeCatalogKind) {
			continue
		}
		r, provider, err := probeTarget(ctx, tx, p.routeID)
		if err != nil {
			return probeBatch{}, err
		}
		token := probeRevision(r, provider)
		if token == "" {
			return probeBatch{}, errors.New("invalid verification target")
		}
		if len(batch.jobs) == 0 {
			batch.provider = provider
			batch.route = r
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO health_probe_runs(incident_id,started_at,day,charged,kind,status,generation,provider_id)
     VALUES(?,?,?,?,?,'reserved',?,?)`, p.incidentID, now.UnixMilli(), day, boolInt(len(batch.jobs) == 0), p.NextKind, p.generation, p.providerID)
		if err != nil {
			return probeBatch{}, err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return probeBatch{}, err
		}
		batch.jobs = append(batch.jobs, probeReservation{p, id, token})
		if p.NextKind != probeCatalogKind {
			break
		}
	}
	return batch, tx.Commit()
}

// The job may have been cancelled or reconfigured while it waited for
// the writer. Confirm eligibility at the dispatch boundary. Never hold a DB
// transaction while dialing. Once dispatched, its quota cannot be refunded.
func (s *Server) authorizeProbe(ctx context.Context, b probeBatch, clock func() time.Time) (bool, error) {
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	policy, err := readHealthProbeSettings(ctx, tx)
	if err != nil {
		return false, err
	}
	day := clock().In(s.store.shanghai).Format(time.DateOnly)
	u, err := probeUsage(ctx, tx, day)
	if err != nil {
		return false, err
	}
	if len(b.jobs) == 0 {
		return false, nil
	}
	var latest, reservedAt int64
	err = tx.QueryRowContext(ctx, "SELECT id,started_at FROM health_probe_runs WHERE charged=1 ORDER BY id DESC LIMIT 1").Scan(&latest, &reservedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	valid := u.Attempts <= policy.DailyLimit && latest == b.jobs[0].run
	for _, job := range b.jobs {
		p := job.plan
		// Replan on any policy change, including enabling catalog-first
		// while an otherwise permitted text check was waiting for dispatch.
		if policy != p.policy {
			valid = false
			break
		}
		if _, cooling := s.gateway.cooldowns.active(p.routeID); cooling {
			valid = false
			break
		}
		var present int
		err = tx.QueryRowContext(ctx, `SELECT 1 FROM route_health_incidents i JOIN health_probe_runs h ON i.id=h.incident_id
        LEFT JOIN health_probe_evidence e ON e.route_id=i.route_id `+activeRouteAlert+`
        AND i.id=? AND i.opened_at=? AND i.route_id=? AND h.id=? AND h.day=? AND h.status='reserved'
        AND h.generation=COALESCE(e.generation,0) AND h.dispatched=0
        AND NOT EXISTS(SELECT 1 FROM health_probe_backoff g WHERE g.provider_id=h.provider_id AND (g.rejected OR g.retry_at>?))
        AND h.id=(SELECT MAX(id) FROM health_probe_runs WHERE incident_id=i.id)`, p.incidentID, p.openedAt, p.routeID, job.run, day, clock().UnixMilli()).Scan(&present)
		if errors.Is(err, sql.ErrNoRows) {
			valid = false
			break
		}
		if err != nil {
			return false, err
		}
		r, provider, err := probeTarget(ctx, tx, p.routeID)
		if err != nil {
			return false, err
		}
		if probeRevision(r, provider) != job.target {
			valid = false
			break
		}
	}
	// Recheck after the final database read. Midnight can pass while
	// waiting for a connection or writer, including during authorization.
	dispatchAt := clock()
	valid = valid && day == dispatchAt.In(s.store.shanghai).Format(time.DateOnly) && reservedAt <= dispatchAt.UnixMilli() && dispatchAt.UnixMilli()-reservedAt < 30000
	for _, job := range b.jobs {
		if valid {
			_, err = tx.ExecContext(ctx, "UPDATE health_probe_runs SET dispatched=1,started_at=? WHERE id=? AND dispatched=0", dispatchAt.UnixMilli(), job.run)
		} else {
			_, err = tx.ExecContext(ctx, "DELETE FROM health_probe_runs WHERE id=? AND dispatched=0 AND status='reserved'", job.run)
		}
		if err != nil {
			return false, err
		}
	}
	return valid, tx.Commit()
}

func (s *Server) finishProbes(ctx context.Context, b probeBatch, now time.Time, result healthProbeResult, names map[string]bool) error {
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	policy, err := readHealthProbeSettings(ctx, tx)
	if err != nil {
		return err
	}
	sameProvider := false
	authFailure := result.HTTPStatus == 401 || result.HTTPStatus == 402 || result.HTTPStatus == 403
	if result.RetryAfter > 0 || authFailure {
		provider, err := scanProvider(tx.QueryRowContext(ctx, "SELECT "+providerColumns+" FROM providers WHERE id=?", b.provider.ID))
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		sameProvider = err == nil && !providerEndpointChanged(b.provider, provider)
		if sameProvider {
			retry := int64(0)
			if result.RetryAfter > 0 {
				retry = now.Add(result.RetryAfter).UnixMilli()
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO health_probe_backoff(provider_id,rejected,retry_at) VALUES (?,?,?)
                ON CONFLICT(provider_id) DO UPDATE SET rejected=MAX(rejected,excluded.rejected),retry_at=MAX(retry_at,excluded.retry_at)`, b.provider.ID, boolInt(authFailure), retry); err != nil {
				return err
			}
		}
	}
	for _, job := range b.jobs {
		p := job.plan
		status := result.Status
		var streak int64
		err := tx.QueryRowContext(ctx, `SELECT pm.missing_streak FROM route_health_incidents i
      JOIN routes r ON r.id=i.route_id JOIN provider_models pm ON pm.id=r.provider_model_id `+activeRouteAlert+
			" AND i.id=? AND i.opened_at=? AND i.route_id=?", p.incidentID, p.openedAt, p.routeID).Scan(&streak)
		if errors.Is(err, sql.ErrNoRows) {
			status = "stale"
		} else if err != nil {
			return err
		} else {
			r, provider, err := probeTarget(ctx, tx, p.routeID)
			if err != nil {
				return err
			}
			if job.target != probeRevision(r, provider) || p.streak != streak ||
				(p.NextKind == probeCatalogKind && !policy.CatalogEnabled) || (p.NextKind != probeCatalogKind && !policy.TextEnabled) {
				status = "stale"
			}
		}
		if status == "ok" && p.NextKind == probeCatalogKind {
			name := p.model
			if b.provider.Protocol == ProtocolGemini {
				name = strings.TrimPrefix(name, "models/")
			}
			if !names[name] {
				status = "missing"
			} else if p.problem == routeHealthCatalogMissing {
				// Only the matching missing model can recover. Never apply incomplete
				// catalogs to other models or make a provider-wide sync look successful.
				res, err := tx.ExecContext(ctx, `UPDATE provider_models SET missing_streak=0,last_seen_at=?
          WHERE id=(SELECT provider_model_id FROM routes WHERE id=?) AND managed_by_sync=1 AND missing_streak>=3`, now.UnixMilli(), p.routeID)
				if err != nil {
					return err
				}
				if n, err := res.RowsAffected(); err != nil {
					return err
				} else if n == 1 {
					if _, err = tx.ExecContext(ctx, "UPDATE routes SET available=1,updated_at=? WHERE id=?", now.UnixMilli(), p.routeID); err != nil {
						return err
					}
				} else {
					status = "stale"
				}
			}
		}
		code := result.HTTPStatus
		if status == "stale" {
			if authFailure && sameProvider {
				// A changed switch does not fix the provider's rejected credential.
				status = "http_error"
			} else {
				code = 0
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE health_probe_runs SET status=?,http_status=?,tokens=?,cost_nano=?
     WHERE id=? AND (incident_id=? OR incident_id IS NULL) AND status='reserved'`, status, code, result.Tokens, result.CostNano, job.run, p.incidentID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Server) runHealthProbe(ctx context.Context, now time.Time) error {
	started := time.Now()
	clock := func() time.Time { return now.Add(time.Since(started)) }
	if !s.probeMu.TryLock() {
		return nil
	}
	defer s.probeMu.Unlock()
	if m := s.memory; m != nil {
		if snapshot := m.Snapshot(); snapshot.State != "normal" || snapshot.Waiting > 0 {
			return nil
		}
	}
	// The ordinary path with no open incidents takes a read only.
	var present int
	if err := s.store.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM route_health_incidents i "+activeRouteAlert+")").Scan(&present); err != nil || present == 0 {
		return err
	}
	b, err := s.reserveProbes(ctx, clock())
	if err != nil || len(b.jobs) == 0 {
		return err
	}
	allowed, err := s.authorizeProbe(ctx, b, clock)
	if err != nil || !allowed {
		return err
	}
	var names map[string]bool
	var result healthProbeResult
	switch b.jobs[0].plan.NextKind {
	case probeCatalogKind:
		names, result = s.probeCatalog(ctx, b.provider)
	case probeTextKind:
		result = s.probeText(ctx, b.route, false)
	case probeStreamKind:
		result = s.probeText(ctx, b.route, true)
	default:
		return fmt.Errorf("unexpected verification mode")
	}
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return s.finishProbes(finish, b, clock(), result, names)
}

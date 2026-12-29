package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func activeHealth(t *testing.T, store *Store, at time.Time) routeHealthResponse {
	t.Helper()
	report, err := store.routeHealthReport(t.Context(), at, true)
	if err != nil {
		t.Fatal(err)
	}
	if report.Alerts == nil || report.ProviderAlerts == nil {
		t.Fatal("empty alert collections must be arrays")
	}
	return report
}

func TestHealthAckAttemptRecurrence(t *testing.T) {
	ctx := t.Context()
	store := testStore(t)
	key, group := seedGateway(t, store, "https://first.invalid", "https://second.invalid")
	route := group.Routes[0]
	now := time.Now().UTC().Truncate(time.Second)
	sequence := 0
	finish := func(success bool, attempts int) {
		t.Helper()
		now = now.Add(time.Second)
		sequence++
		id := fmt.Sprintf("ack-%d", sequence)
		if err := store.ReserveRequest(ctx, key, group.Name, id, now); err != nil {
			t.Fatal(err)
		}
		a := AttemptLog{RouteID: route.ID, Status: "failed", HTTPStatus: 503}
		if success {
			a.Status, a.HTTPStatus = "success", 200
		}
		record := RequestRecord{ID: id, ActualRoute: &route, StartedAt: now, Success: success, HTTPStatus: a.HTTPStatus}
		for range attempts {
			record.Attempts = append(record.Attempts, a)
		}
		if err := store.FinishRequest(ctx, record); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want int) routeHealthResponse {
		t.Helper()
		now = now.Add(time.Second)
		if err := store.refreshRouteHealth(ctx, now); err != nil {
			t.Fatal(err)
		}
		report := activeHealth(t, store, now)
		if len(report.Alerts) != want {
			t.Fatalf("after %d requests, wanted %d active alerts, got %#v", sequence, want, report.Alerts)
		}
		return report
	}
	for range 5 {
		finish(false, 1)
	}
	check(0)
	finish(false, 1)
	first := check(1).Alerts[0]
	ack := healthAcknowledgement{"route", first.ID, first.AckToken}
	if err := store.acknowledgeHealth(ctx, ack, now); err != nil {
		t.Fatal(err)
	}
	path := store.Path()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	var err error
	store, err = OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if got := check(0).Items[0]; got.Health != "degraded" || got.Failures != 6 {
		t.Fatalf("ack changed live route health: %#v", got)
	}
	history, err := store.routeHealth(ctx, now)
	if err != nil || len(history.Alerts) != 1 || history.Alerts[0].ClosedAt != nil {
		t.Fatalf("ack unexpectedly closed the incident: %#v %v", history, err)
	}
	finish(false, 5) // retries do not create independent votes
	check(0)
	finish(false, 1)
	check(0) // including the old votes would already have reopened it
	for range 3 {
		finish(true, 1)
	}
	check(0)
	finish(false, 1)
	finish(false, 1)
	check(0) // four of seven is below 60%
	finish(false, 1)
	check(0) // first qualifying round
	check(0) // no new failures
	finish(false, 1)
	next := check(1).Alerts[0]
	if next.ID == first.ID || next.Failures != 10 || next.Attempts != 13 {
		t.Fatalf("new incident included old attempts: %#v", next)
	}
	var conflict *APIError
	if !errors.As(store.acknowledgeHealth(ctx, ack, now), &conflict) || conflict.Status != http.StatusConflict {
		t.Fatal("old acknowledgement must conflict")
	}
	history, err = store.routeHealth(ctx, now)
	if err != nil || len(history.Alerts) != 2 || history.Alerts[1].CloseReason != "repeated" || history.Alerts[1].RecoveredAt != nil {
		t.Fatalf("incorrect recurrence history: %#v %v", history.Alerts, err)
	}

	// A probe can prove recovery while all the old failures are still fresh.
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := closeRouteHealthIncident(ctx, tx, route.ID, routeHealthAttemptFailure, "recovered", now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	check(0)
	finish(false, 1)
	check(0)
	for range 4 {
		finish(false, 1)
	}
	check(0)
	finish(false, 1)
	third := check(1).Alerts[0]
	if err := store.acknowledgeHealth(ctx, healthAcknowledgement{"route", third.ID, third.AckToken}, now); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		now = now.Add(24 * time.Hour)
		finish(false, 1)
		check(0)
	}
	now = now.Add(31 * 24 * time.Hour)
	check(0)
	history, err = store.routeHealth(ctx, now)
	if err != nil || len(history.Alerts) != 3 || history.Alerts[0].ID != third.ID || history.Alerts[0].ClosedAt != nil ||
		history.Alerts[1].RecoveredAt == nil || history.Alerts[2].CloseReason != "repeated" {
		t.Fatalf("refresh should preserve both closed history and the acknowledged incident: %#v %v", history.Alerts, err)
	}
	for range 5 {
		finish(true, 1)
	}
	check(0)
	history, err = store.routeHealth(ctx, now)
	if err != nil || len(history.Alerts) != 3 || history.Alerts[0].ID != third.ID || history.Alerts[0].RecoveredAt == nil {
		t.Fatalf("actual successes should still resolve an acknowledged incident: %#v %v", history.Alerts, err)
	}
}

func TestHealthAckCatalogRecurrence(t *testing.T) {
	ctx := t.Context()
	store := testStore(t)
	provider, err := store.CreateProvider(ctx, ProviderInput{Name: "catalog", Protocol: "openai", BaseURL: "https://catalog.invalid"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	discover := func(model string, authoritative bool, failure error) {
		t.Helper()
		result := DiscoveryResult{Models: []DiscoveredModel{{ID: model}}, Authoritative: authoritative}
		if err := store.ApplyDiscovery(ctx, provider, result, "test", now, failure); err != nil {
			t.Fatal(err)
		}
	}
	discover("model", true, nil)
	models, err := store.ListProviderModels(ctx, provider.ID)
	if err != nil || len(models) != 1 {
		t.Fatalf("discovered models: %#v %v", models, err)
	}
	if _, err := store.CreateRoute(ctx, RouteInput{ProviderModelID: models[0].ID, Alias: "catalog", Enabled: true, CostType: "unknown"}); err != nil {
		t.Fatal(err)
	}
	check := func(want int) routeHealthResponse {
		t.Helper()
		now = now.Add(time.Second)
		if err := store.refreshRouteHealth(ctx, now); err != nil {
			t.Fatal(err)
		}
		report := activeHealth(t, store, now)
		if len(report.Alerts) != want || report.Items[0].CatalogAvailable {
			t.Fatalf("wanted %d visible catalog alerts with route unavailable: %#v", want, report)
		}
		return report
	}
	for range 3 {
		discover("other", true, nil)
	}
	first := check(1).Alerts[0]
	discover("other", true, nil) // acknowledge the latest streak, not the opening streak
	if err := store.acknowledgeHealth(ctx, healthAcknowledgement{"route", first.ID, first.AckToken}, now); err != nil {
		t.Fatal(err)
	}
	check(0)
	discover("other", true, errors.New("sync failed"))
	discover("other", false, nil)
	for range 2 {
		discover("other", true, nil)
		check(0)
	}
	discover("other", true, nil)
	repeated := check(1).Alerts[0]
	if repeated.ID == first.ID || repeated.MissingStreak != 7 {
		t.Fatalf("incorrect repeat: %#v", repeated)
	}
	if err := store.acknowledgeHealth(ctx, healthAcknowledgement{"route", repeated.ID, repeated.AckToken}, now); err != nil {
		t.Fatal(err)
	}
	// Recovery and three new misses can all happen between health refreshes.
	discover("model", true, nil)
	for range 3 {
		discover("other", true, nil)
	}
	current := check(1).Alerts[0]
	if current.ID == repeated.ID || current.MissingStreak != 3 {
		t.Fatalf("new catalog loss suppressed by a previous acknowledgement: %#v", current)
	}
	if err := store.acknowledgeHealth(ctx, healthAcknowledgement{"route", current.ID, current.AckToken}, now); err != nil {
		t.Fatal(err)
	}
	enable := func(enabled bool) {
		t.Helper()
		if _, err := store.UpdateRoute(ctx, current.RouteID, RouteInput{ProviderModelID: models[0].ID, Alias: "catalog", Enabled: enabled}); err != nil {
			t.Fatal(err)
		}
	}
	enable(false)
	check(0)
	history, err := store.routeHealth(ctx, now)
	if err != nil || len(history.Alerts) == 0 || history.Alerts[0].CloseReason != "route_disabled" {
		t.Fatalf("disabling must close the incident: %#v %v", history.Alerts, err)
	}
	now = now.Add(31 * 24 * time.Hour)
	check(0)
	enable(true)
	check(0)
	for range 2 {
		discover("other", true, nil)
		check(0)
	}
	discover("other", true, nil)
	current = check(1).Alerts[0]
	if err := store.acknowledgeHealth(ctx, healthAcknowledgement{"route", current.ID, current.AckToken}, now); err != nil {
		t.Fatal(err)
	}
	// A successful detail lookup must also clear the disabled baseline and
	// close the acknowledged incident before a rapid second disappearance.
	if _, err := store.ApplyModelDetail(ctx, provider, models[0].ID, DiscoveredModel{ID: "model", Metadata: json.RawMessage(`{"id":"model"}`)}); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		discover("other", true, nil)
	}
	if next := check(1).Alerts[0]; next.MissingStreak != 3 || next.ID == current.ID {
		t.Fatalf("detail recovery did not reset the catalog incident: %#v", next)
	}
	if _, err := store.AddManualModel(ctx, provider.ID, "model"); err != nil {
		t.Fatal(err)
	}
	history, err = store.routeHealth(ctx, now)
	if err != nil || len(history.Alerts) == 0 || history.Alerts[0].RecoveredAt == nil || !history.Items[0].CatalogAvailable {
		t.Fatalf("manual recovery did not atomically close the incident: %#v %v", history, err)
	}
}

func TestHealthAckProviderAPI(t *testing.T) {
	ctx := t.Context()
	store := testStore(t)
	server := testServer(t, store)
	memorySettingsSession(t, server)
	provider, err := store.CreateProvider(ctx, ProviderInput{Name: "sync", Protocol: "openai", BaseURL: "https://sync.invalid"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE providers SET last_sync_error='failed' WHERE id=?`, provider.ID); err != nil {
		t.Fatal(err)
	}
	check := func(want int) string {
		t.Helper()
		w := memoryAdminCall(server, "/admin/api/route-health?active=1", "")
		var report routeHealthResponse
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &report) != nil || report.Alerts == nil ||
			report.ProviderAlerts == nil || len(report.ProviderAlerts) != want {
			t.Fatalf("wanted %d provider alerts: %d %s", want, w.Code, w.Body.String())
		}
		if want == 0 {
			return ""
		}
		alert := report.ProviderAlerts[0]
		if alert.ProviderID != provider.ID || alert.ProviderName != provider.Name || alert.LastSyncError != "failed" || alert.AckToken == "" {
			t.Fatalf("invalid provider alert: %#v", alert)
		}
		return alert.AckToken
	}
	post := func(token string, session, csrf bool, want int) {
		t.Helper()
		body := fmt.Sprintf(`{"kind":"provider","id":%d,"ack_token":%q}`, provider.ID, token)
		r := httptest.NewRequest(http.MethodPost, "/admin/api/route-health/acknowledge", strings.NewReader(body))
		r.Host = server.cfg.AdminHost
		r.Header.Set("Origin", "https://"+r.Host)
		r.Header.Set("Content-Type", "application/json")
		if session {
			r.AddCookie(&http.Cookie{Name: sessionCookie, Value: playgroundSSESession})
		}
		if csrf {
			r.AddCookie(&http.Cookie{Name: csrfCookie, Value: playgroundSSECSRF})
			r.Header.Set("X-CSRF-Token", playgroundSSECSRF)
		}
		w := httptest.NewRecorder()
		server.Handler().ServeHTTP(w, r)
		if w.Code != want || want == 200 && strings.TrimSpace(w.Body.String()) != `{"ok":true}` ||
			want == 409 && !strings.Contains(w.Body.String(), "health_alert_changed") {
			t.Fatalf("wanted %d, got %d %s", want, w.Code, w.Body.String())
		}
	}
	sync := func(failure error) {
		t.Helper()
		if err := store.ApplyDiscovery(ctx, provider, DiscoveryResult{}, "manual", time.Now(), failure); err != nil {
			t.Fatal(err)
		}
	}
	legacy := check(1)
	post(legacy, false, false, 401)
	post(legacy, true, false, 403)
	post("", true, true, 400)
	post(legacy, true, true, 200)
	post(legacy, true, true, 409)
	check(0)
	if current, err := store.Provider(ctx, provider.ID); err != nil || current.LastSyncError != "failed" {
		t.Fatalf("underlying sync error was cleared: %v", err)
	}
	sync(errors.New("failed"))
	check(0)
	sync(errors.New("failed"))
	next := check(1)
	post(legacy, true, true, 409)
	sync(errors.New("failed"))
	post(next, true, true, 409)
	post(check(1), true, true, 200)
	sync(errors.New("failed"))
	check(0)
	sync(nil)
	check(0)
	sync(errors.New("failed"))
	check(0)
	sync(errors.New("failed"))
	check(1)
}

func TestHealthAckVisibilityAndVersions(t *testing.T) {
	ctx := t.Context()
	store := testStore(t)
	_, group := seedGateway(t, store, "https://first.invalid", "https://second.invalid")
	visible := group.Routes[0].ID
	now := time.Now().UTC()
	// More than a whole page of newer, acknowledged incidents must not
	// crowd an older unacknowledged one out of the active view.
	if _, err := store.db.ExecContext(ctx, `
WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<?)
INSERT INTO provider_models(provider_id,upstream_model,first_seen_at)
  SELECT ?, 'extra-'||i, 1 FROM n;
INSERT INTO routes(provider_model_id,route_alias,created_at,updated_at)
  SELECT id,upstream_model,1,1 FROM provider_models WHERE upstream_model LIKE 'extra-%';
INSERT INTO route_health_incidents(route_id,provider_name,upstream_model,kind,opened_at,missing_streak,attempts,failures,timeouts,fallback_hidden_failures)
  SELECT id,'mock',route_alias,'attempt_failure',id,0,5,5,0,0 FROM routes;
INSERT INTO route_health_acknowledgements(incident_id,acknowledged_at,missing_streak)
  SELECT id,1000,0 FROM route_health_incidents WHERE route_id<>?`, routeHealthAlertLimit, group.Routes[0].ProviderID, visible); err != nil {
		t.Fatal(err)
	}
	report := activeHealth(t, store, now)
	if len(report.Alerts) != 1 || report.Alerts[0].RouteID != visible {
		t.Fatalf("active alerts limited before filtering: %#v", report.Alerts)
	}
	first := report.Alerts[0]
	ack := healthAcknowledgement{"route", first.ID, first.AckToken}
	results := make(chan error, 2)
	for range 2 {
		go func() { results <- store.acknowledgeHealth(ctx, ack, now) }()
	}
	success := 0
	for range 2 {
		var conflict *APIError
		if err := <-results; err == nil {
			success++
		} else if !errors.As(err, &conflict) || conflict.Status != 409 {
			t.Fatal(err)
		}
	}
	if success != 1 || len(activeHealth(t, store, now).Alerts) != 0 {
		t.Fatal("only one concurrent acknowledgement should be applied")
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE route_health_incidents SET closed_at=1001`); err != nil {
		t.Fatal(err)
	}
	if err := store.refreshRouteHealth(ctx, now); err != nil {
		t.Fatal(err)
	}
	// Simulate an old database that removed a row and reused its ID.
	if _, err := store.db.ExecContext(ctx, "DELETE FROM route_health_incidents WHERE id=?", first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO route_health_incidents(id,route_id,provider_name,upstream_model,kind,opened_at,missing_streak,attempts,failures,timeouts,fallback_hidden_failures)
VALUES(?,?,'mock','model','attempt_failure',?,0,5,5,0,0)`, first.ID, visible, now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	var conflict *APIError
	if !errors.As(store.acknowledgeHealth(ctx, ack, now), &conflict) || conflict.Status != 409 {
		t.Fatal("a delayed click acknowledged a reused ID")
	}
	if alerts := activeHealth(t, store, now).Alerts; len(alerts) != 1 || alerts[0].AckToken == first.AckToken {
		t.Fatal("new incident inherited a deleted version")
	}
}

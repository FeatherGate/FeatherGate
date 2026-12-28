package app

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"
)

func TestRouteHealthAttemptClassification(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		source string
		stage  string
		code   string
		want   routeHealthAttemptOutcome
	}{
		{name: "legacy HTTP failure", status: 502, want: routeHealthFailure},
		{name: "legacy HTTP timeout", status: 504, want: routeHealthTimeout},
		{name: "upstream timer", source: "upstream", code: "upstream_idle_timeout", status: 200, want: routeHealthTimeout},
		{name: "interrupted upstream stream", source: "upstream", code: "upstream_missing_terminal", status: 200, want: routeHealthFailure},
		{name: "downstream cancellation", source: "downstream", code: "downstream_closed", status: 200, want: routeHealthIgnored},
		{name: "legacy downstream cancellation", status: 499, want: routeHealthIgnored},
		{name: "request validation", source: "upstream", code: "upstream_http_error", status: 400, want: routeHealthIgnored},
		{name: "request preparation", source: "upstream", stage: "prepare", status: 0, want: routeHealthIgnored},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempt := AttemptLog{Status: "failed", HTTPStatus: tc.status}
			if tc.source != "" {
				attempt.Diagnostics = &AttemptDiagnostics{ErrorSource: tc.source, ErrorStage: tc.stage, ErrorCode: tc.code}
			}
			if got := classifyRouteHealthAttempt(attempt); got != tc.want {
				t.Errorf("classification = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRouteHealthAttemptIncidentAndRecovery(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	key, group := seedGateway(t, store, "https://one.example", "https://two.example")
	routes, err := store.GroupRoutes(ctx, group.ID)
	if err != nil || len(routes) != 2 {
		t.Fatalf("group routes: %v, %v", routes, err)
	}
	primary, fallback := routes[0], routes[1]
	now := time.Date(2026, 11, 9, 5, 0, 0, 0, time.UTC)
	sequence := 0
	finish := func(at time.Time, actual *Route, attempts ...AttemptLog) {
		t.Helper()
		sequence++
		id := fmt.Sprintf("health-request-%d", sequence)
		if err := store.ReserveRequest(ctx, key, group.Name, id, at); err != nil {
			t.Fatal(err)
		}
		if err := store.FinishRequest(ctx, RequestRecord{
			ID: id, GroupID: &group.ID, ActualRoute: actual, Success: actual != nil,
			HTTPStatus: http.StatusOK, StartedAt: at, DurationMS: 100, Attempts: attempts,
		}); err != nil {
			t.Fatal(err)
		}
	}
	refresh := func(at time.Time) routeHealthResponse {
		t.Helper()
		if err := store.refreshRouteHealth(ctx, at); err != nil {
			t.Fatal(err)
		}
		response, err := store.routeHealth(ctx, at)
		if err != nil {
			t.Fatal(err)
		}
		if len(response.Items) != 2 || response.Items[0].RouteID != primary.ID || response.Items[1].RouteID != fallback.ID {
			t.Fatalf("unexpected catalog: %#v", response.Items)
		}
		return response
	}
	failed := AttemptLog{RouteID: primary.ID, Status: "failed", HTTPStatus: 503}
	timeout := AttemptLog{RouteID: primary.ID, Status: "failed", Diagnostics: &AttemptDiagnostics{
		ErrorSource: "upstream", ErrorCode: "upstream_header_timeout",
	}}
	fallbackSuccess := AttemptLog{RouteID: fallback.ID, Status: "success", HTTPStatus: 200}
	finish(now.Add(-time.Second), &fallback, timeout, failed, failed, failed, failed, fallbackSuccess)
	initial := refresh(now)
	if row := initial.Items[0]; row.Health != "unknown" || row.Attempts != 5 || row.FallbackHiddenFailures != 5 || len(initial.Alerts) != 0 {
		t.Fatalf("one retried request should not qualify: %#v", initial)
	}
	for i := range 4 {
		finish(now.Add(time.Duration(i+1)*time.Second), &fallback, failed, fallbackSuccess)
	}
	finish(now.Add(5*time.Second), nil, AttemptLog{RouteID: primary.ID, Status: "failed", Diagnostics: &AttemptDiagnostics{
		ErrorSource: "downstream", ErrorCode: "downstream_closed",
	}})
	first := refresh(now.Add(time.Minute))
	if row := first.Items[0]; row.Health != "degraded" || row.Failures != 9 || row.Timeouts != 1 || len(first.Alerts) != 0 {
		t.Fatalf("first qualifying sample or cancellation classification: %#v", first)
	}
	if row := first.Items[1]; row.Health != "healthy" || row.Failures != 0 || row.Successes != 5 {
		t.Fatalf("fallback route received another route's failures: %#v", row)
	}
	if repeated := refresh(now.Add(2 * time.Minute)); len(repeated.Alerts) != 0 {
		t.Fatalf("repeating the same sample opened an incident: %#v", repeated.Alerts)
	}

	path := store.Path()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	var version int
	if err := store.db.QueryRowContext(ctx, "SELECT MAX(version) FROM schema_migrations").Scan(&version); err != nil || version != supportedSchemaVersion {
		t.Fatalf("additive schema changed version: %d, %v", version, err)
	}
	finish(now.Add(2*time.Minute+time.Second), &fallback, timeout, fallbackSuccess)
	opened := refresh(now.Add(3 * time.Minute))
	if len(opened.Alerts) != 1 || opened.Alerts[0].Kind != routeHealthAttemptFailure ||
		opened.Alerts[0].RouteID != primary.ID || opened.Alerts[0].FallbackHiddenFailures != 10 || opened.Alerts[0].Timeouts != 2 ||
		opened.Alerts[0].ClosedAt != nil {
		t.Fatalf("confirmed incident: %#v", opened.Alerts)
	}
	if again := refresh(now.Add(4 * time.Minute)); len(again.Alerts) != 1 || again.Alerts[0].ID != opened.Alerts[0].ID {
		t.Fatalf("duplicate incident: %#v", again.Alerts)
	}
	stale := refresh(now.Add(18 * time.Minute))
	if stale.Items[0].Health != "unknown" || stale.Items[0].LastAttemptAt == nil || stale.Items[0].Attempts != 0 ||
		len(stale.Alerts) != 1 || stale.Alerts[0].ClosedAt != nil {
		t.Fatalf("silence is not recovery: %#v", stale)
	}
	primarySuccess := AttemptLog{RouteID: primary.ID, Status: "success", HTTPStatus: 200}
	for i := range 5 {
		finish(now.Add(18*time.Minute+time.Duration(i+1)*time.Second), &primary, primarySuccess)
	}
	recovered := refresh(now.Add(19 * time.Minute))
	if recovered.Items[0].Health != "healthy" || len(recovered.Alerts) != 1 ||
		recovered.Alerts[0].ID != opened.Alerts[0].ID || recovered.Alerts[0].RecoveredAt == nil ||
		recovered.Alerts[0].CloseReason != "recovered" {
		t.Fatalf("recovery did not close the existing incident: %#v", recovered)
	}
}

func TestRouteHealthCatalogAlertFollowsAuthoritativeMissingStreak(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	provider, err := store.CreateProvider(ctx, ProviderInput{Name: "catalog", Protocol: "openai", BaseURL: "https://upstream.example"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	discover := func(model string, authoritative bool) {
		t.Helper()
		result := DiscoveryResult{Models: []DiscoveredModel{{ID: model}}, Authoritative: authoritative, HTTPStatus: 200}
		if err := store.ApplyDiscovery(ctx, provider, result, "manual", now, nil); err != nil {
			t.Fatal(err)
		}
	}
	discover("model", true)
	models, err := store.ListProviderModels(ctx, provider.ID)
	if err != nil || len(models) != 1 {
		t.Fatalf("provider models: %v, %v", models, err)
	}
	route, err := store.CreateRoute(ctx, RouteInput{ProviderModelID: models[0].ID, Alias: "catalog-route", Enabled: true, CostType: "unknown"})
	if err != nil {
		t.Fatal(err)
	}
	refresh := func() routeHealthResponse {
		t.Helper()
		now = now.Add(time.Minute)
		if err := store.refreshRouteHealth(ctx, now); err != nil {
			t.Fatal(err)
		}
		response, err := store.routeHealth(ctx, now)
		if err != nil {
			t.Fatal(err)
		}
		if len(response.Items) != 1 || response.Items[0].RouteID != route.ID || !response.Items[0].Enabled || response.Items[0].Health != "unknown" {
			t.Fatalf("catalog should remain independent of enabled state and attempt health: %#v", response)
		}
		return response
	}
	discover("other-model", false)
	if current := refresh(); current.Items[0].MissingStreak != 0 || len(current.Alerts) != 0 {
		t.Fatalf("non-authoritative omission counted: %#v", current)
	}
	for want := 1; want <= 3; want++ {
		discover("other-model", true)
		current := refresh()
		if current.Items[0].MissingStreak != want || current.Items[0].CatalogReason != "missing_from_catalog" ||
			current.Items[0].CatalogAvailable != (want < 3) {
			t.Fatalf("wrong catalog state after %d misses: %#v", want, current)
		}
		if want < 3 && len(current.Alerts) != 0 {
			t.Fatalf("catalog alert opened early: %#v", current.Alerts)
		}
	}
	missing := refresh()
	if len(missing.Alerts) != 1 || missing.Alerts[0].Kind != routeHealthCatalogMissing || missing.Alerts[0].MissingStreak != 3 ||
		missing.Alerts[0].ClosedAt != nil {
		t.Fatalf("wrong catalog incident: %#v", missing.Alerts)
	}
	discover("model", true)
	returned := refresh()
	if !returned.Items[0].CatalogAvailable || returned.Items[0].MissingStreak != 0 || len(returned.Alerts) != 1 ||
		returned.Alerts[0].ID != missing.Alerts[0].ID || returned.Alerts[0].RecoveredAt == nil {
		t.Fatalf("catalog recovery was not recorded: %#v", returned)
	}
}

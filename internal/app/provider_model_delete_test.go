package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func cleanupModelFixture(t *testing.T, store *Store, name string, withRoute bool) (Provider, ProviderModel) {
	t.Helper()
	ctx := context.Background()
	provider, err := store.CreateProvider(ctx, ProviderInput{Name: name, Protocol: ProtocolOpenAI, BaseURL: "https://example.com/v1", APIKey: "fixture-only", AutoSync: boolp(false)})
	if err != nil {
		t.Fatal(err)
	}
	present := DiscoveryResult{Authoritative: true, HTTPStatus: 200, Models: []DiscoveredModel{{ID: "shared-model"}}}
	if err = store.ApplyDiscovery(ctx, provider, present, "test", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	models, err := store.ListProviderModels(ctx, provider.ID)
	if err != nil || len(models) != 1 {
		t.Fatalf("models=%v err=%v", models, err)
	}
	model := models[0]
	if withRoute {
		route, err := store.CreateRoute(ctx, RouteInput{ProviderModelID: model.ID, Alias: name + "-route", Enabled: true, PublicVisible: true, CostType: "free"})
		if err != nil {
			t.Fatal(err)
		}
		model.Route = &route
	}
	return provider, model
}

func missCleanupModel(t *testing.T, store *Store, provider Provider) {
	t.Helper()
	if err := store.ApplyDiscovery(context.Background(), provider, DiscoveryResult{Authoritative: true, HTTPStatus: 200}, "test", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteMissingProviderModelCascadesOnlySelectedModel(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	provider, model := cleanupModelFixture(t, store, "removed", true)
	otherProvider, other := cleanupModelFixture(t, store, "retained", true)
	group, err := store.CreateGroup(ctx, "mixed-group", []int64{other.Route.ID, model.Route.ID}, true)
	if err != nil {
		t.Fatal(err)
	}
	emptyGroup, err := store.CreateGroup(ctx, "becomes-empty", []int64{model.Route.ID}, true)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.reservePlaygroundRequest(ctx, model.Route.Alias, "cleanup-history", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	if err = store.FinishRequest(ctx, RequestRecord{ID: "cleanup-history", GroupID: &group.ID, ActualRoute: model.Route, Success: true, HTTPStatus: 200}); err != nil {
		t.Fatal(err)
	}
	if err = store.reservePlaygroundRequest(ctx, model.Route.Alias, "cleanup-in-flight", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	missCleanupModel(t, store, provider)
	if err = store.DeleteMissingProviderModel(ctx, provider.ID, model.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = store.ProviderModel(ctx, provider.ID, model.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("deleted model still exists: %v", err)
	}
	if _, err = store.Route(ctx, model.Route.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("deleted route still exists: %v", err)
	}
	if _, _, err = store.ResolveModel(ctx, model.Route.Alias); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("deleted public alias still resolves: %v", err)
	}
	for groupID, wantRoutes := range map[int64][]int64{group.ID: {other.Route.ID}, emptyGroup.ID: {}} {
		got, err := store.Group(ctx, groupID)
		if err != nil {
			t.Fatalf("group must survive: %v", err)
		}
		ids := make([]int64, 0, len(got.Routes))
		for _, route := range got.Routes {
			ids = append(ids, route.ID)
		}
		if !slices.Equal(ids, wantRoutes) {
			t.Fatalf("group %d routes=%v want=%v", groupID, ids, wantRoutes)
		}
	}
	var routeID sql.NullInt64
	var alias, providerName string
	if err = store.db.QueryRowContext(ctx, `SELECT actual_route_id,actual_route_alias,provider_name FROM request_logs WHERE id='cleanup-history'`).Scan(&routeID, &alias, &providerName); err != nil || routeID.Valid || alias != model.Route.Alias || providerName != provider.Name {
		t.Fatalf("history was lost or changed: route=%v alias=%q provider=%q err=%v", routeID, alias, providerName, err)
	}
	if err = store.FinishRequest(ctx, RequestRecord{ID: "cleanup-in-flight", GroupID: &group.ID, ActualRoute: model.Route, Success: true, HTTPStatus: 200, DurationMS: 1234}); err != nil {
		t.Fatalf("request completing after model deletion lost its result: %v", err)
	}
	var success, status, duration int
	if err = store.db.QueryRowContext(ctx, `SELECT actual_route_id,actual_route_alias,success,http_status,duration_ms FROM request_logs WHERE id='cleanup-in-flight'`).Scan(&routeID, &alias, &success, &status, &duration); err != nil || routeID.Valid || alias != model.Route.Alias || success != 1 || status != 200 || duration != 1234 {
		t.Fatalf("in-flight completion lost: route=%v alias=%q success=%d status=%d duration=%d err=%v", routeID, alias, success, status, duration, err)
	}
	for _, id := range []int64{provider.ID, otherProvider.ID} {
		if _, err = store.Provider(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	retained, err := store.ProviderModel(ctx, otherProvider.ID, other.ID)
	if err != nil || retained.Route == nil || retained.Route.ID != other.Route.ID || retained.MissingStreak != 0 {
		t.Fatalf("other provider's same-name model changed: %+v err=%v", retained, err)
	}
	publicModels, err := store.PublicModels(ctx, DownstreamKey{PermissionMode: "all"})
	if err != nil || slices.Contains(publicModels, model.Route.Alias) || !slices.Contains(publicModels, other.Route.Alias) {
		t.Fatalf("public models=%v err=%v", publicModels, err)
	}
	missCleanupModel(t, store, provider)
	models, err := store.ListProviderModels(ctx, provider.ID)
	if err != nil || len(models) != 0 {
		t.Fatalf("missing sync recreated deleted model: %v err=%v", models, err)
	}
	if err = store.ApplyDiscovery(ctx, provider, DiscoveryResult{Authoritative: true, HTTPStatus: 200, Models: []DiscoveredModel{{ID: model.UpstreamModel}}}, "test", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	models, err = store.ListProviderModels(ctx, provider.ID)
	if err != nil || len(models) != 1 || models[0].Route != nil || models[0].MissingStreak != 0 {
		t.Fatalf("rediscovery must remain unenabled: %v err=%v", models, err)
	}
}

func TestDeleteMissingProviderModelGuardsAndRollback(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	provider, model := cleanupModelFixture(t, store, "guarded", true)
	missCleanupModel(t, store, provider)
	if err := store.DeleteMissingProviderModel(ctx, provider.ID+1, model.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("wrong provider err=%v", err)
	}
	if _, err := store.db.ExecContext(ctx, `CREATE TRIGGER fail_cleanup BEFORE DELETE ON routes BEGIN SELECT RAISE(ABORT, 'test rollback'); END`); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteMissingProviderModel(ctx, provider.ID, model.ID); err == nil {
		t.Fatal("cascade failure was ignored")
	}
	stillPresent, err := store.ProviderModel(ctx, provider.ID, model.ID)
	if err != nil || stillPresent.Route == nil || stillPresent.MissingStreak != 1 {
		t.Fatalf("failed deletion partially committed: %+v err=%v", stillPresent, err)
	}
	if err = store.ApplyDiscovery(ctx, provider, DiscoveryResult{Authoritative: true, HTTPStatus: 200, Models: []DiscoveredModel{{ID: model.UpstreamModel}}}, "test", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	var apiErr *APIError
	err = store.DeleteMissingProviderModel(ctx, provider.ID, model.ID)
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict || apiErr.Code != "model_not_missing" {
		t.Fatalf("recovered model deletion err=%v", err)
	}
	stillPresent, err = store.ProviderModel(ctx, provider.ID, model.ID)
	if err != nil || stillPresent.Route == nil || !stillPresent.Route.Available || stillPresent.MissingStreak != 0 {
		t.Fatalf("recovered configuration changed: %+v err=%v", stillPresent, err)
	}
}

func TestAdminProviderModelDeleteValidationAndProtection(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	provider, model := cleanupModelFixture(t, store, "api", false)
	missCleanupModel(t, store, provider)
	server := testServer(t, store)
	admin, err := store.Admin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.CreateSession(ctx, "cleanup-session-fixture", "cleanup-csrf-fixture", admin.SessionEpoch, "127.0.0.1", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	base := fmt.Sprintf("/admin/api/providers/%d/models/%d", provider.ID, model.ID)
	for _, tc := range []struct {
		name, path    string
		session, csrf bool
		want          int
	}{
		{"anonymous", base + "?confirm=true", false, false, http.StatusUnauthorized},
		{"missing csrf", base + "?confirm=true", true, false, http.StatusForbidden},
		{"unconfirmed", base, true, true, http.StatusConflict},
		{"invalid model", fmt.Sprintf("/admin/api/providers/%d/models/nope?confirm=true", provider.ID), true, true, http.StatusBadRequest},
		{"invalid provider", fmt.Sprintf("/admin/api/providers/0/models/%d?confirm=true", model.ID), true, true, http.StatusBadRequest},
		{"wrong provider", fmt.Sprintf("/admin/api/providers/%d/models/%d?confirm=true", provider.ID+1, model.ID), true, true, http.StatusNotFound},
		{"confirmed without route", base + "?confirm=true", true, true, http.StatusNoContent},
		{"already deleted", base + "?confirm=true", true, true, http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodDelete, tc.path, nil)
			r.Host = server.cfg.AdminHost
			if tc.session {
				r.AddCookie(&http.Cookie{Name: sessionCookie, Value: "cleanup-session-fixture"})
			}
			if tc.csrf {
				r.Header.Set("Origin", "https://"+server.cfg.AdminHost)
				r.AddCookie(&http.Cookie{Name: csrfCookie, Value: "cleanup-csrf-fixture"})
				r.Header.Set("X-CSRF-Token", "cleanup-csrf-fixture")
			}
			w := httptest.NewRecorder()
			server.Handler().ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("status=%d want=%d body=%s", w.Code, tc.want, w.Body.String())
			}
			if tc.name == "unconfirmed" && !strings.Contains(w.Body.String(), `"confirmation_required":true`) {
				t.Fatalf("missing confirmation detail: %s", w.Body.String())
			}
		})
	}
}

func TestCancelProviderModelEnablementKeepsCatalogAfterSync(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	provider, model := cleanupModelFixture(t, store, "cancel", true)
	group, err := store.CreateGroup(ctx, "cancel-group", []int64{model.Route.ID}, true)
	if err != nil {
		t.Fatal(err)
	}
	server := testServer(t, store)
	r := httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/admin/api/routes/%d?confirm=true&provider_model_id=%d", model.Route.ID, model.ID), nil)
	r.SetPathValue("id", fmt.Sprint(model.Route.ID))
	w := httptest.NewRecorder()
	server.adminRouteDelete(w, r)
	if w.Code != http.StatusNoContent {
		t.Fatalf("cancel status=%d body=%s", w.Code, w.Body.String())
	}
	if err = store.ApplyDiscovery(ctx, provider, DiscoveryResult{Authoritative: true, HTTPStatus: 200, Models: []DiscoveredModel{{ID: model.UpstreamModel}}}, "test", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	retained, err := store.ProviderModel(ctx, provider.ID, model.ID)
	if err != nil || retained.Route != nil {
		t.Fatalf("cancel must preserve unenabled model: %+v err=%v", retained, err)
	}
	group, err = store.Group(ctx, group.ID)
	if err != nil || len(group.Routes) != 0 {
		t.Fatalf("group membership survived cancellation: %+v err=%v", group, err)
	}
}

func TestCancelProviderModelRejectsReassignedRoute(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	_, oldModel := cleanupModelFixture(t, store, "old-owner", true)
	newProvider, newModel := cleanupModelFixture(t, store, "new-owner", false)
	group, err := store.CreateGroup(ctx, "reassigned-group", []int64{oldModel.Route.ID}, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.UpdateRoute(ctx, oldModel.Route.ID, RouteInput{ProviderModelID: newModel.ID, Alias: oldModel.Route.Alias, Enabled: true, PublicVisible: true, CostType: "free"}); err != nil {
		t.Fatal(err)
	}
	server := testServer(t, store)
	for _, expected := range []string{fmt.Sprint(oldModel.ID), "bad", "0", ""} {
		r := httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/admin/api/routes/%d?confirm=true&provider_model_id=%s", oldModel.Route.ID, expected), nil)
		r.SetPathValue("id", fmt.Sprint(oldModel.Route.ID))
		w := httptest.NewRecorder()
		server.adminRouteDelete(w, r)
		want := http.StatusBadRequest
		if expected == fmt.Sprint(oldModel.ID) {
			want = http.StatusConflict
		}
		if w.Code != want {
			t.Fatalf("expected model=%q status=%d want=%d body=%s", expected, w.Code, want, w.Body.String())
		}
	}
	retained, err := store.ProviderModel(ctx, newProvider.ID, newModel.ID)
	if err != nil || retained.Route == nil || retained.Route.ID != oldModel.Route.ID {
		t.Fatalf("stale cancellation deleted reassigned route: %+v err=%v", retained, err)
	}
	group, err = store.Group(ctx, group.ID)
	if err != nil || len(group.Routes) != 1 || group.Routes[0].ID != oldModel.Route.ID {
		t.Fatalf("stale cancellation changed memberships: %+v err=%v", group, err)
	}
}

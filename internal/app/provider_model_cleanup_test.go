package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func missCleanupModelTimes(t *testing.T, store *Store, provider Provider, count int) {
	t.Helper()
	for i := 0; i < count; i++ {
		missCleanupModel(t, store, provider)
	}
}

func cleanupPreviewIDs(preview ProviderModelCleanupPreview) []int64 {
	ids := make([]int64, 0, len(preview.Items))
	for _, item := range preview.Items {
		ids = append(ids, item.ID)
	}
	return ids
}

func TestProviderModelCleanupEligibilityAndScope(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	provider4, model4 := cleanupModelFixture(t, store, "threshold-four", true)
	provider5, model5 := cleanupModelFixture(t, store, "threshold-five", false)
	manual, err := store.AddManualModel(ctx, provider5.ID, "manual-never-clean")
	if err != nil {
		t.Fatal(err)
	}
	missCleanupModelTimes(t, store, provider4, 4)
	missCleanupModelTimes(t, store, provider5, 5)
	// Even an inconsistent imported/manual streak cannot make a manual model
	// eligible: managed_by_sync is part of the deletion predicate.
	if _, err = store.db.ExecContext(ctx, `UPDATE provider_models SET missing_streak=99 WHERE id=?`, manual.ID); err != nil {
		t.Fatal(err)
	}
	all, err := store.PreviewProviderModelCleanup(ctx, 0)
	if err != nil || !slices.Equal(cleanupPreviewIDs(all), []int64{model5.ID}) || all.MinMissingStreak != 5 || all.ModelCount != 1 || all.RouteCount != 0 || all.GroupCount != 0 || all.MembershipCount != 0 || len(all.PreviewToken) != 64 {
		t.Fatalf("all preview=%+v err=%v", all, err)
	}
	if all.Items[0].RouteID != nil || all.Items[0].LastSeenAt == nil || all.Items[0].Groups == nil {
		t.Fatalf("preview nullable fields/empty groups=%+v", all.Items[0])
	}
	again, err := store.PreviewProviderModelCleanup(ctx, 0)
	if err != nil || all.PreviewToken != again.PreviewToken {
		t.Fatalf("unchanged preview token changed: %s %s err=%v", all.PreviewToken, again.PreviewToken, err)
	}
	scoped, err := store.PreviewProviderModelCleanup(ctx, provider4.ID)
	if err != nil || scoped.ModelCount != 0 || scoped.Items == nil || scoped.ProviderID != provider4.ID {
		t.Fatalf("four-miss scope preview=%+v err=%v", scoped, err)
	}
	if _, err = store.PreviewProviderModelCleanup(ctx, provider5.ID+1000); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("nonexistent provider err=%v", err)
	}
	var apiErr *APIError
	if _, err = store.PreviewProviderModelCleanup(ctx, -1); !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest {
		t.Fatalf("negative scope err=%v", err)
	}
	// Scope is included in the token, even when candidate lists are identical.
	scoped, err = store.PreviewProviderModelCleanup(ctx, provider5.ID)
	if err != nil || scoped.PreviewToken == all.PreviewToken {
		t.Fatalf("token did not bind provider scope: %+v err=%v", scoped, err)
	}
	if _, err = store.CleanupProviderModels(ctx, provider5.ID, all.PreviewToken); !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict {
		t.Fatalf("cross-scope token err=%v", err)
	}
	deleted, err := store.CleanupProviderModels(ctx, provider5.ID, scoped.PreviewToken)
	if err != nil || !slices.Equal(cleanupPreviewIDs(deleted), []int64{model5.ID}) {
		t.Fatalf("deleted=%+v err=%v", deleted, err)
	}
	for _, item := range []struct{ providerID, modelID int64 }{{provider4.ID, model4.ID}, {provider5.ID, manual.ID}} {
		if _, err = store.ProviderModel(ctx, item.providerID, item.modelID); err != nil {
			t.Fatalf("excluded model deleted: %+v err=%v", item, err)
		}
	}
}

func TestProviderModelCleanupIgnoresSyncAndRequestFailures(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	provider, model := cleanupModelFixture(t, store, "failure-not-absence", true)
	missCleanupModelTimes(t, store, provider, 4)
	for i := 0; i < 5; i++ {
		if err := store.ApplyDiscovery(ctx, provider, DiscoveryResult{Authoritative: true, HTTPStatus: 500}, "test", time.Now(), errors.New("upstream failed")); err != nil {
			t.Fatal(err)
		}
		if err := store.ApplyDiscovery(ctx, provider, DiscoveryResult{Authoritative: false, HTTPStatus: 200}, "test", time.Now(), nil); err != nil {
			t.Fatal(err)
		}
		requestID := fmt.Sprintf("failure-not-absence-%d", i)
		if err := store.reservePlaygroundRequest(ctx, model.Route.Alias, requestID, time.Now(), nil); err != nil {
			t.Fatal(err)
		}
		if err := store.FinishRequest(ctx, RequestRecord{ID: requestID, ActualRoute: model.Route, Success: false, HTTPStatus: 500, FinalError: "upstream failed"}); err != nil {
			t.Fatal(err)
		}
	}
	preview, err := store.PreviewProviderModelCleanup(ctx, 0)
	if err != nil || preview.ModelCount != 0 {
		t.Fatalf("errors made model eligible: %+v err=%v", preview, err)
	}
	retained, err := store.ProviderModel(ctx, provider.ID, model.ID)
	if err != nil || retained.MissingStreak != 4 {
		t.Fatalf("failures changed missing streak: %+v err=%v", retained, err)
	}
	missCleanupModel(t, store, provider)
	preview, err = store.PreviewProviderModelCleanup(ctx, 0)
	if err != nil || preview.ModelCount != 1 || preview.Items[0].MissingStreak != 5 {
		t.Fatalf("fifth authoritative absence not eligible: %+v err=%v", preview, err)
	}
}

func TestProviderModelCleanupCascadesBatchAndPreservesGroupsLogs(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	firstProvider, first := cleanupModelFixture(t, store, "batch-first", true)
	secondProvider, second := cleanupModelFixture(t, store, "batch-second", true)
	retainedProvider, retained := cleanupModelFixture(t, store, "batch-retained", true)
	mixed, err := store.CreateGroup(ctx, "batch-mixed", []int64{first.Route.ID, retained.Route.ID, second.Route.ID}, true)
	if err != nil {
		t.Fatal(err)
	}
	empty, err := store.CreateGroup(ctx, "batch-empty", []int64{first.Route.ID, second.Route.ID}, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, model := range []ProviderModel{first, second} {
		requestID := fmt.Sprintf("batch-history-%d", model.ID)
		if err = store.reservePlaygroundRequest(ctx, model.Route.Alias, requestID, time.Now(), nil); err != nil {
			t.Fatal(err)
		}
		if err = store.FinishRequest(ctx, RequestRecord{ID: requestID, GroupID: &mixed.ID, ActualRoute: model.Route, Success: true, HTTPStatus: 200}); err != nil {
			t.Fatal(err)
		}
	}
	missCleanupModelTimes(t, store, firstProvider, 5)
	missCleanupModelTimes(t, store, secondProvider, 6)
	preview, err := store.PreviewProviderModelCleanup(ctx, 0)
	if err != nil || preview.ModelCount != 2 || preview.RouteCount != 2 || preview.GroupCount != 2 || preview.MembershipCount != 4 {
		t.Fatalf("preview impact=%+v err=%v", preview, err)
	}
	deleted, err := store.CleanupProviderModels(ctx, 0, preview.PreviewToken)
	if err != nil || deleted.PreviewToken != preview.PreviewToken || !slices.Equal(cleanupPreviewIDs(deleted), cleanupPreviewIDs(preview)) || deleted.MembershipCount != 4 {
		t.Fatalf("delete response=%+v err=%v", deleted, err)
	}
	for _, item := range preview.Items {
		if _, err = store.ProviderModel(ctx, item.ProviderID, item.ID); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("deleted model exists: %+v err=%v", item, err)
		}
		if _, err = store.Route(ctx, *item.RouteID); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("deleted route exists: %+v err=%v", item, err)
		}
		var routeID sql.NullInt64
		var alias, providerName string
		var groupID int64
		err = store.db.QueryRowContext(ctx, `SELECT actual_route_id,actual_route_alias,provider_name,model_group_id FROM request_logs WHERE id=?`, fmt.Sprintf("batch-history-%d", item.ID)).Scan(&routeID, &alias, &providerName, &groupID)
		if err != nil || routeID.Valid || alias != item.RouteAlias || providerName != item.ProviderName || groupID != mixed.ID {
			t.Fatalf("request history changed: route=%v alias=%q provider=%q group=%d err=%v", routeID, alias, providerName, groupID, err)
		}
	}
	for groupID, want := range map[int64][]int64{mixed.ID: {retained.Route.ID}, empty.ID: {}} {
		group, err := store.Group(ctx, groupID)
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]int64, 0, len(group.Routes))
		for _, route := range group.Routes {
			ids = append(ids, route.ID)
		}
		if !slices.Equal(ids, want) {
			t.Fatalf("surviving group %d routes=%v want=%v", groupID, ids, want)
		}
	}
	if _, err = store.ProviderModel(ctx, retainedProvider.ID, retained.ID); err != nil {
		t.Fatalf("noncandidate model deleted: %v", err)
	}
}

func TestProviderModelCleanupRejectsChangedSnapshot(t *testing.T) {
	for _, change := range []string{"recovery", "new eligibility", "already deleted", "membership", "membership order", "route alias"} {
		t.Run(change, func(t *testing.T) {
			store := testStore(t)
			ctx := context.Background()
			provider, model := cleanupModelFixture(t, store, "stale-candidate", true)
			otherProvider, other := cleanupModelFixture(t, store, "stale-other", true)
			group, err := store.CreateGroup(ctx, "stale-group", []int64{model.Route.ID, other.Route.ID}, true)
			if err != nil {
				t.Fatal(err)
			}
			missCleanupModelTimes(t, store, provider, 5)
			missCleanupModelTimes(t, store, otherProvider, 4)
			preview, err := store.PreviewProviderModelCleanup(ctx, 0)
			if err != nil {
				t.Fatal(err)
			}
			switch change {
			case "recovery":
				err = store.ApplyDiscovery(ctx, provider, DiscoveryResult{Authoritative: true, HTTPStatus: 200, Models: []DiscoveredModel{{ID: model.UpstreamModel}}}, "test", time.Now(), nil)
			case "new eligibility":
				missCleanupModel(t, store, otherProvider)
			case "already deleted":
				err = store.DeleteMissingProviderModel(ctx, provider.ID, model.ID)
			case "membership":
				_, err = store.UpdateGroup(ctx, group.ID, group.Name, true, true, []int64{other.Route.ID})
			case "membership order":
				_, err = store.UpdateGroup(ctx, group.ID, group.Name, true, true, []int64{other.Route.ID, model.Route.ID})
			case "route alias":
				_, err = store.db.ExecContext(ctx, `UPDATE routes SET route_alias='edited-stale-route' WHERE id=?`, model.Route.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			var apiErr *APIError
			if _, err = store.CleanupProviderModels(ctx, 0, preview.PreviewToken); !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict || apiErr.Code != "cleanup_preview_stale" || !strings.Contains(apiErr.Message, "刷新") {
				t.Fatalf("stale preview err=%v", err)
			}
			if change != "already deleted" {
				if _, err = store.ProviderModel(ctx, provider.ID, model.ID); err != nil {
					t.Fatalf("stale cleanup deleted previewed model: %v", err)
				}
			}
			if _, err = store.ProviderModel(ctx, otherProvider.ID, other.ID); err != nil {
				t.Fatalf("stale cleanup deleted unseen model: %v", err)
			}
		})
	}
}

func TestProviderModelCleanupBatchRollsBackOnCascadeFailure(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	firstProvider, first := cleanupModelFixture(t, store, "rollback-first", true)
	secondProvider, second := cleanupModelFixture(t, store, "rollback-second", true)
	group, err := store.CreateGroup(ctx, "rollback-group", []int64{first.Route.ID, second.Route.ID}, true)
	if err != nil {
		t.Fatal(err)
	}
	missCleanupModelTimes(t, store, firstProvider, 5)
	missCleanupModelTimes(t, store, secondProvider, 5)
	preview, err := store.PreviewProviderModelCleanup(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Fail on the second candidate, after the first candidate's cascade, so the
	// test exercises rollback of already executed deletions and memberships.
	if _, err = store.db.ExecContext(ctx, fmt.Sprintf(`CREATE TRIGGER fail_batch_cleanup BEFORE DELETE ON routes WHEN OLD.id=%d BEGIN SELECT RAISE(ABORT, 'test batch rollback'); END`, second.Route.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err = store.CleanupProviderModels(ctx, 0, preview.PreviewToken); err == nil {
		t.Fatal("cascade failure ignored")
	}
	after, err := store.PreviewProviderModelCleanup(ctx, 0)
	if err != nil || after.PreviewToken != preview.PreviewToken {
		t.Fatalf("failed batch partially committed: before=%+v after=%+v err=%v", preview, after, err)
	}
	retained, err := store.Group(ctx, group.ID)
	if err != nil || len(retained.Routes) != 2 {
		t.Fatalf("failed batch lost memberships: %+v err=%v", retained, err)
	}
}

func TestAdminProviderModelCleanupProtectionAndValidation(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	provider, model := cleanupModelFixture(t, store, "batch-api", false)
	missCleanupModelTimes(t, store, provider, 5)
	server := testServer(t, store)
	admin, err := store.Admin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.CreateSession(ctx, "batch-session-fixture", "batch-csrf-fixture", admin.SessionEpoch, "127.0.0.1", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	base := "/admin/api/provider-model-cleanup"
	request := func(method, path, body string, session, csrf bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Host = server.cfg.AdminHost
		if session {
			r.AddCookie(&http.Cookie{Name: sessionCookie, Value: "batch-session-fixture"})
		}
		if csrf {
			r.Header.Set("Origin", "https://"+server.cfg.AdminHost)
			r.AddCookie(&http.Cookie{Name: csrfCookie, Value: "batch-csrf-fixture"})
			r.Header.Set("X-CSRF-Token", "batch-csrf-fixture")
		}
		w := httptest.NewRecorder()
		server.Handler().ServeHTTP(w, r)
		return w
	}
	for _, tc := range []struct {
		name, method, path, body string
		session, csrf            bool
		want                     int
	}{
		{"anonymous preview", http.MethodGet, base, "", false, false, http.StatusUnauthorized},
		{"anonymous cleanup", http.MethodPost, base, `{}`, false, false, http.StatusUnauthorized},
		{"missing csrf", http.MethodPost, base, `{}`, true, false, http.StatusForbidden},
		{"negative query", http.MethodGet, base + "?provider_id=-1", "", true, false, http.StatusBadRequest},
		{"invalid query", http.MethodGet, base + "?provider_id=oops", "", true, false, http.StatusBadRequest},
		{"duplicate scope", http.MethodGet, base + "?provider_id=0&provider_id=1", "", true, false, http.StatusBadRequest},
		{"unknown provider", http.MethodGet, base + fmt.Sprintf("?provider_id=%d", provider.ID+1000), "", true, false, http.StatusNotFound},
		{"invalid JSON", http.MethodPost, base, `{`, true, true, http.StatusBadRequest},
		{"null body", http.MethodPost, base, `null`, true, true, http.StatusBadRequest},
		{"unknown property", http.MethodPost, base, `{"confirm":true,"extra":1}`, true, true, http.StatusBadRequest},
		{"multiple bodies", http.MethodPost, base, `{"confirm":true} {"confirm":true}`, true, true, http.StatusBadRequest},
		{"negative body scope", http.MethodPost, base, `{"provider_id":-1,"confirm":true,"preview_token":"token"}`, true, true, http.StatusBadRequest},
		{"string body scope", http.MethodPost, base, `{"provider_id":"0","confirm":true,"preview_token":"token"}`, true, true, http.StatusBadRequest},
		{"null body scope", http.MethodPost, base, `{"provider_id":null,"confirm":true,"preview_token":"token"}`, true, true, http.StatusBadRequest},
		{"missing confirmation", http.MethodPost, base, `{"preview_token":"token"}`, true, true, http.StatusConflict},
		{"missing token", http.MethodPost, base, `{"confirm":true}`, true, true, http.StatusBadRequest},
		{"stale token", http.MethodPost, base, `{"confirm":true,"preview_token":"token"}`, true, true, http.StatusConflict},
		{"unknown body provider", http.MethodPost, base, fmt.Sprintf(`{"provider_id":%d,"confirm":true,"preview_token":"token"}`, provider.ID+1000), true, true, http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := request(tc.method, tc.path, tc.body, tc.session, tc.csrf)
			if w.Code != tc.want {
				t.Fatalf("status=%d want=%d body=%s", w.Code, tc.want, w.Body.String())
			}
		})
	}
	w := request(http.MethodGet, base+fmt.Sprintf("?provider_id=%d", provider.ID), "", true, false)
	if w.Code != http.StatusOK {
		t.Fatalf("preview status=%d body=%s", w.Code, w.Body.String())
	}
	var preview ProviderModelCleanupPreview
	if err = json.Unmarshal(w.Body.Bytes(), &preview); err != nil || preview.ModelCount != 1 {
		t.Fatalf("preview=%+v err=%v", preview, err)
	}
	body := fmt.Sprintf(`{"provider_id":%d,"confirm":true,"preview_token":%q}`, provider.ID, preview.PreviewToken)
	w = request(http.MethodPost, base, body, true, true)
	if w.Code != http.StatusOK {
		t.Fatalf("cleanup status=%d body=%s", w.Code, w.Body.String())
	}
	var deleted ProviderModelCleanupPreview
	if err = json.Unmarshal(w.Body.Bytes(), &deleted); err != nil || !slices.Equal(cleanupPreviewIDs(deleted), []int64{model.ID}) || deleted.ModelCount != 1 || deleted.RouteCount != 0 {
		t.Fatalf("deleted response=%+v err=%v", deleted, err)
	}
	w = request(http.MethodPost, base, body, true, true)
	if w.Code != http.StatusConflict {
		t.Fatalf("replayed nonempty cleanup status=%d body=%s", w.Code, w.Body.String())
	}
}

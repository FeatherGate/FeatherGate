package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"
)

func TestAdminRevision(t *testing.T) {
	store := testStore(t)
	key, group := seedGateway(t, store, "https://one.invalid/v1", "https://two.invalid/v1")
	r1, r2 := group.Routes[0], group.Routes[1]
	server := testServer(t, store)
	t.Cleanup(server.CloseUpstreams)
	admin, err := store.Admin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const session, csrf = "revision-session", "revision-csrf"
	if err := store.CreateSession(t.Context(), session, csrf, admin.SessionEpoch, "127.0.0.1", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	call := func(method, path string, body []byte) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/admin/api/"+path, bytes.NewReader(body))
		r.Host = server.cfg.AdminHost
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "https://"+r.Host)
		r.Header.Set("X-CSRF-Token", csrf)
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: session})
		r.AddCookie(&http.Cookie{Name: csrfCookie, Value: csrf})
		w := httptest.NewRecorder()
		server.Handler().ServeHTTP(w, r)
		return w
	}

	type row struct {
		ID             int64
		Revision       string
		ModelCount     int        `json:"model_count"`
		RouteCount     int        `json:"route_count"`
		LastUsedAt     *time.Time `json:"last_used_at"`
		Name, Note     string
		Enabled        *bool
		Alias          string   `json:"route_alias"`
		PermissionMode string   `json:"permission_mode"`
		AllowedModels  []string `json:"allowed_models"`
		Routes         []struct{ ID int64 }
	}
	list := func(t *testing.T, resource string) map[int64]row {
		t.Helper()
		w := call(http.MethodGet, resource, nil)
		var data struct{ Items []row }
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &data) != nil || len(data.Items) == 0 {
			t.Fatalf("GET %s status=%d body=%s", resource, w.Code, w.Body)
		}
		rows := make(map[int64]row)
		for _, item := range data.Items {
			if item.Revision == "" {
				t.Fatalf("%s/%d missing revision", resource, item.ID)
			}
			rows[item.ID] = item
		}
		return rows
	}
	saved := func(t *testing.T, w *httptest.ResponseRecorder, original row) row {
		t.Helper()
		var item row
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &item) != nil {
			t.Fatalf("PATCH status=%d body=%s", w.Code, w.Body)
		}
		if item.ID != original.ID || item.Revision == "" || item.Revision == original.Revision {
			t.Fatalf("expected a new revision for id=%d, got %+v", original.ID, item)
		}
		return item
	}
	conflict := func(t *testing.T, w *httptest.ResponseRecorder) {
		t.Helper()
		var data struct{ Error struct{ Code string } }
		if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &data) != nil || data.Error.Code != "config_conflict" {
			t.Fatalf("expected config_conflict, got status=%d body=%s", w.Code, w.Body)
		}
	}

	type patch = map[string]any
	provider := func(name, url, note string) patch {
		return patch{"name": name, "protocol": "openai", "base_url": url, "note": note}
	}
	route := func(alias string, enabled bool) patch {
		return patch{"provider_model_id": r1.ProviderModelID, "route_alias": alias, "enabled": enabled, "public_visible": true, "cost_type": "free", "capabilities": r1.Capabilities}
	}
	for _, tc := range []struct {
		resource    string
		id          int64
		edit, stale patch
		want        func(row) bool
	}{
		{"providers", r1.ProviderID,
			provider("p1", r1.ProviderBaseURL, "new note"),
			provider("renamed", r1.ProviderBaseURL, ""),
			func(v row) bool { return v.Name == "p1" && v.Note == "new note" }},
		{"routes", r1.ID,
			route(r1.Alias, false),
			route("renamed-route", true),
			func(v row) bool { return v.Alias == r1.Alias && v.Enabled != nil && !*v.Enabled }},
		{"model-groups", group.ID,
			patch{"name": group.Name, "route_ids": []int64{r2.ID, r1.ID}},
			patch{"name": "renamed-group", "route_ids": []int64{r1.ID, r2.ID}},
			func(v row) bool {
				return v.Name == group.Name && len(v.Routes) == 2 && v.Routes[0].ID == r2.ID && v.Routes[1].ID == r1.ID
			}},
		{"keys", key.ID,
			patch{"name": key.Name, "permission_mode": "selected", "allowed_models": []string{r2.Alias}},
			patch{"name": "renamed-key", "permission_mode": "all"},
			func(v row) bool {
				return v.Name == key.Name && v.PermissionMode == "selected" && slices.Equal(v.AllowedModels, []string{r2.Alias})
			}},
	} {
		t.Run(tc.resource, func(t *testing.T) {
			original := list(t, tc.resource)[tc.id]
			if tc.resource == "keys" {
				if err := store.ReserveRequest(t.Context(), key, group.Name, "before-edit", time.Now()); err != nil {
					t.Fatal(err)
				}
				store.EndRequest("before-edit")
			}
			path := fmt.Sprintf("%s/%d", tc.resource, tc.id)
			tc.edit["revision"], tc.stale["revision"] = original.Revision, original.Revision
			updated := saved(t, call(http.MethodPatch, path, mustJSON(t, tc.edit)), original)
			if tc.resource == "keys" && updated.LastUsedAt == nil {
				t.Error("key PATCH lost its last usage timestamp")
			}
			if tc.resource == "providers" && (updated.ModelCount != 1 || updated.RouteCount != 1) {
				t.Error("provider PATCH lost its model and route counts")
			}
			if !tc.want(updated) {
				t.Fatalf("unexpected PATCH result: %+v", updated)
			}
			conflict(t, call(http.MethodPatch, path, mustJSON(t, tc.stale)))
			if got := list(t, tc.resource)[tc.id]; !reflect.DeepEqual(got, updated) {
				t.Fatalf("after conflict got %+v, want %+v", got, updated)
			}

			// The same payload remains a valid update for clients without revisions.
			delete(tc.stale, "revision")
			legacy := saved(t, call(http.MethodPatch, path, mustJSON(t, tc.stale)), updated)
			if got := list(t, tc.resource)[tc.id]; !reflect.DeepEqual(got, legacy) || tc.want(got) {
				t.Fatalf("legacy PATCH did not persist: %+v", got)
			}
		})
	}

	t.Run("concurrent writers", func(t *testing.T) {
		before := list(t, "providers")
		target, other := before[r1.ProviderID], before[r2.ProviderID]
		start := make(chan struct{})
		results := make(chan *httptest.ResponseRecorder, 2)
		for _, note := range []string{"writer A", "writer B"} {
			in := provider(target.Name, r1.ProviderBaseURL, note)
			in["revision"] = target.Revision
			body := mustJSON(t, in)
			go func() {
				<-start
				results <- call(http.MethodPatch, fmt.Sprintf("providers/%d", target.ID), body)
			}()
		}
		close(start)
		a, b := <-results, <-results
		if a.Code != http.StatusOK {
			a, b = b, a
		}
		winner := saved(t, a, target)
		conflict(t, b)
		if got := list(t, "providers")[target.ID]; !reflect.DeepEqual(got, winner) {
			t.Fatalf("persisted %+v, winner %+v", got, winner)
		}

		in := provider(other.Name, r2.ProviderBaseURL, "independent")
		in["revision"] = other.Revision
		saved(t, call(http.MethodPatch, fmt.Sprintf("providers/%d", other.ID), mustJSON(t, in)), other)
	})

	t.Run("provider origin and credential stay paired", func(t *testing.T) {
		original := list(t, "providers")[r1.ProviderID]
		path := fmt.Sprintf("providers/%d", original.ID)
		write := func(in patch) *httptest.ResponseRecorder {
			return call(http.MethodPatch, path, mustJSON(t, in))
		}
		// The first write changes the address and supplies a new credential.
		next := provider(original.Name, "https://third.invalid/v1", original.Note)
		next["revision"], next["api_key"] = original.Revision, "synthetic-replacement"
		changed := saved(t, write(next), original)
		// A stale form that only edited its note must not put the new key on the old host.
		stale := provider(original.Name, r1.ProviderBaseURL, "old form")
		stale["revision"] = original.Revision
		conflict(t, write(stale))
		for _, url := range []string{r1.ProviderBaseURL, "http://third.invalid/v1", "https://third.invalid:8443/v1"} {
			in := provider(original.Name, url, "old form")
			in["api_key"] = "  "
			w := write(in) // A legacy caller is also subject to the origin guard.
			var response struct{ Error APIError }
			if w.Code != http.StatusBadRequest || json.Unmarshal(w.Body.Bytes(), &response) != nil || response.Error.Code != "provider_key_required" {
				t.Fatalf("expected provider_key_required for %s, got %d", url, w.Code)
			}
		}
		for _, invalid := range []any{"", " ", nil, 5} {
			in := provider(original.Name, "https://third.invalid/v1", "invalid revision")
			in["revision"] = invalid
			if w := write(in); w.Code != http.StatusBadRequest {
				t.Errorf("malformed revision was accepted: %d", w.Code)
			}
		}
		update := provider(original.Name, "https://THIRD.invalid:443/v2", "changed path")
		update["revision"] = changed.Revision
		saved(t, write(update), changed)
		p, err := store.Provider(t.Context(), original.ID)
		if err != nil || p.BaseURL != update["base_url"] || p.APIKey != next["api_key"] {
			t.Fatal("same-origin path change failed to preserve the new credential")
		}
		if err := store.DeleteProvider(t.Context(), original.ID); err != nil {
			t.Fatal(err)
		}
		conflict(t, write(update))
	})
}

func TestProviderOriginComparison(t *testing.T) {
	for _, pair := range [][2]string{
		{"https://example.invalid/path", "https://EXAMPLE.invalid:443/v1"},
		{"http://example.invalid:80", "http://example.invalid/v2"},
		{"https://[::1]", "https://[::1]:443/api"},
	} {
		if err := validateProviderTargetChange(pair[0], pair[1], true, ""); err != nil {
			t.Errorf("same origin rejected: %v", err)
		}
	}
	for _, pair := range [][2]string{
		{"https://one.invalid", "https://two.invalid"},
		{"https://[fe80::1%25zoneA]", "https://[fe80::1%25zonea]"},
		{"https://k.invalid", "https://K.invalid"},
	} {
		if validateProviderTargetChange(pair[0], pair[1], true, "") == nil {
			t.Errorf("credential reused across distinct host spellings: %v", pair)
		}
	}
}

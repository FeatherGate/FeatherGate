package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

func TestAdminRouteDeleteRevision(t *testing.T) {
	for _, entry := range []string{"routes", "provider models"} {
		t.Run(entry, func(t *testing.T) {
			store := testStore(t)
			_, group := seedGateway(t, store, "https://one.invalid/v1", "https://two.invalid/v1")
			target, other := group.Routes[0], group.Routes[1]
			server := testServer(t, store)
			t.Cleanup(server.CloseUpstreams)
			admin, err := store.Admin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			const session, csrf = "route-delete-session", "route-delete-csrf"
			if err := store.CreateSession(t.Context(), session, csrf, admin.SessionEpoch, "127.0.0.1", time.Now().Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
			call := func(method, path string, body []byte, revisions ...string) *httptest.ResponseRecorder {
				r := httptest.NewRequest(method, "/admin/api/"+path, bytes.NewReader(body))
				r.Host = server.cfg.AdminHost
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("Origin", "https://"+r.Host)
				r.Header.Set("X-CSRF-Token", csrf)
				r.AddCookie(&http.Cookie{Name: sessionCookie, Value: session})
				r.AddCookie(&http.Cookie{Name: csrfCookie, Value: csrf})
				for _, revision := range revisions {
					r.Header.Add("X-Config-Revision", revision)
				}
				w := httptest.NewRecorder()
				server.Handler().ServeHTTP(w, r)
				return w
			}
			readRevision := func() string {
				t.Helper()
				w := call("GET", "routes", nil)
				var routes struct{ Items []Route }
				if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &routes) != nil {
					t.Fatalf("GET routes: %d %s", w.Code, w.Body)
				}
				i := slices.IndexFunc(routes.Items, func(r Route) bool { return r.ID == target.ID })
				if i < 0 || routes.Items[i].Revision == "" {
					t.Fatal("route or revision missing from route list")
				}
				listed := routes.Items[i]
				if entry == "routes" {
					return listed.Revision
				}
				w = call("GET", fmt.Sprintf("providers/%d/models", target.ProviderID), nil)
				var models struct{ Items []ProviderModel }
				if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &models) != nil || len(models.Items) != 1 || models.Items[0].Route == nil {
					t.Fatalf("GET models: %d %s", w.Code, w.Body)
				}
				embedded := models.Items[0].Route
				if embedded.ID != listed.ID || embedded.Revision != listed.Revision {
					t.Errorf("model route %d revision %q differs from listed route %d revision %q", embedded.ID, embedded.Revision, listed.ID, listed.Revision)
				}
				return embedded.Revision
			}
			path := fmt.Sprintf("routes/%d", target.ID)
			confirmed := path + "?confirm=true"
			if entry == "provider models" {
				confirmed += fmt.Sprintf("&provider_model_id=%d", target.ProviderModelID)
			}
			old := readRevision()
			patch := map[string]any{"provider_model_id": target.ProviderModelID, "route_alias": "renamed", "enabled": true, "public_visible": true, "cost_type": "free"}
			w := call("PATCH", path, mustJSON(t, patch))
			var updated Route
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &updated) != nil || updated.Revision == "" || updated.Revision == old {
				t.Fatalf("PATCH: %d %s", w.Code, w.Body)
			}
			checkConflict := func(w *httptest.ResponseRecorder, code string) {
				t.Helper()
				var response struct{ Error struct{ Code string } }
				if w.Code != 409 || json.Unmarshal(w.Body.Bytes(), &response) != nil || response.Error.Code != code {
					t.Errorf("expected %s, got %d %s", code, w.Code, w.Body)
				}
			}
			checkConflict(call("DELETE", confirmed, nil, old), "config_conflict")
			checkIntact := func() {
				t.Helper()
				got, err := store.Group(t.Context(), group.ID)
				if err != nil || len(got.Routes) != 2 || got.Routes[0].ID != target.ID || got.Routes[0].Alias != "renamed" || got.Routes[1].ID != other.ID {
					t.Fatalf("refused deletion changed group: %d members, err=%v", len(got.Routes), err)
				}
			}
			checkIntact()
			current := readRevision()
			if current != updated.Revision {
				t.Fatal("fresh route revision differs from PATCH response")
			}
			for _, headers := range [][]string{{""}, {"  "}, {current, current}, {current + ", " + current}} {
				if w := call("DELETE", confirmed, nil, headers...); w.Code != 400 {
					t.Fatalf("malformed headers: %d %s", w.Code, w.Body)
				}
			}
			wrong := fmt.Sprintf("%s?confirm=true&provider_model_id=%d", path, other.ProviderModelID)
			checkConflict(call("DELETE", wrong, nil, current), "route_model_changed")
			w = call("DELETE", path, nil, current)
			var prompt struct {
				Required bool     `json:"confirmation_required"`
				Groups   []string `json:"affected_groups"`
			}
			if w.Code != 409 || json.Unmarshal(w.Body.Bytes(), &prompt) != nil || !prompt.Required || !slices.Equal(prompt.Groups, []string{group.Name}) {
				t.Fatalf("missing group confirmation: %d %s", w.Code, w.Body)
			}
			checkIntact()
			if w := call("DELETE", confirmed, nil, current); w.Code != 204 {
				t.Fatalf("current revision: %d %s", w.Code, w.Body)
			}
			got, err := store.Group(t.Context(), group.ID)
			if err != nil || len(got.Routes) != 1 || got.Routes[0].ID != other.ID {
				t.Fatalf("unexpected group after deletion: %d members, err=%v", len(got.Routes), err)
			}
			checkConflict(call("DELETE", confirmed, nil, current), "config_conflict")
			if w := call("DELETE", fmt.Sprintf("routes/%d?confirm=true", other.ID), nil); w.Code != 204 {
				t.Fatalf("legacy deletion: %d %s", w.Code, w.Body)
			}
		})
	}
}

package app

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

func TestAdminCreateGroupEnabled(t *testing.T) {
	store := testStore(t)
	key, seed := seedGateway(t, store, "https://one.invalid/v1", "https://two.invalid/v1")
	server := testServer(t, store)
	t.Cleanup(server.CloseUpstreams)
	admin, err := store.Admin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const session, csrf = "group-session-fixture", "group-csrf-fixture"
	if err := store.CreateSession(t.Context(), session, csrf, admin.SessionEpoch, "127.0.0.1", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name                    string
		enabled, public         *bool
		wantEnabled, wantPublic bool
	}{
		{"disabled", boolp(false), nil, false, true},
		{"default", nil, nil, true, true},
		{"enabled", boolp(true), nil, true, true},
		{"private", nil, boolp(false), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := groupInput{Name: tc.name, Enabled: tc.enabled, PublicVisible: tc.public, RouteIDs: []int64{seed.Routes[0].ID}}
			r := httptest.NewRequest(http.MethodPost, "/admin/api/model-groups", bytes.NewReader(mustJSON(t, input)))
			r.Host = server.cfg.AdminHost
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Origin", "https://"+r.Host)
			r.Header.Set("X-CSRF-Token", csrf)
			r.AddCookie(&http.Cookie{Name: sessionCookie, Value: session})
			r.AddCookie(&http.Cookie{Name: csrfCookie, Value: csrf})
			w := httptest.NewRecorder()
			server.Handler().ServeHTTP(w, r)
			if w.Code != http.StatusCreated {
				t.Fatalf("create status=%d body=%s", w.Code, w.Body)
			}
			var created struct {
				ID      int64 `json:"id"`
				Enabled *bool `json:"enabled"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
				t.Fatal(err)
			}
			if created.Enabled == nil || *created.Enabled != tc.wantEnabled {
				t.Errorf("creation response must include enabled=%t", tc.wantEnabled)
			}
			saved, err := store.Group(t.Context(), created.ID)
			if err != nil {
				t.Fatal(err)
			}
			if saved.Name != tc.name || saved.Enabled != tc.wantEnabled || saved.PublicVisible != tc.wantPublic {
				t.Errorf("stored name=%q enabled=%t public_visible=%t", saved.Name, saved.Enabled, saved.PublicVisible)
			}

			w = request(server.Handler(), http.MethodGet, "/v1/models", server.cfg.APIHost, key.DisplayPrefix, nil)
			if w.Code != http.StatusOK {
				t.Fatalf("list models status=%d", w.Code)
			}
			var catalog struct {
				Data []PublicModelCatalogEntry `json:"data"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &catalog); err != nil {
				t.Fatal(err)
			}
			visible := slices.ContainsFunc(catalog.Data, func(m PublicModelCatalogEntry) bool { return m.ID == tc.name })
			if visible != (tc.wantEnabled && tc.wantPublic) {
				t.Errorf("/v1/models visibility=%t", visible)
			}
			if !tc.wantEnabled || !tc.wantPublic {
				if _, _, err := store.ResolveModel(t.Context(), tc.name); !errors.Is(err, sql.ErrNoRows) {
					t.Errorf("non-public group should not resolve, got %v", err)
				}
			}
		})
	}
}

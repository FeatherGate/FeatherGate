package app

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

func adminActionClient(t *testing.T, store *Store) func(string, string, ...string) *httptest.ResponseRecorder {
	t.Helper()
	server := testServer(t, store)
	t.Cleanup(server.CloseUpstreams)
	admin, err := store.Admin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const session, csrf = "action-session", "action-csrf"
	if err := store.CreateSession(t.Context(), session, csrf, admin.SessionEpoch, "127.0.0.1", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	return func(method, path string, revisions ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/admin/api/"+path, nil)
		r.Host = server.cfg.AdminHost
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
}

func checkActionConflict(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	var data struct {
		Error  struct{ Code string }
		Secret json.RawMessage
	}
	if w.Code != 409 || json.Unmarshal(w.Body.Bytes(), &data) != nil || data.Error.Code != "config_conflict" || data.Secret != nil || bytes.Contains(w.Body.Bytes(), []byte("sk-gw-")) {
		t.Fatalf("expected config_conflict without a secret, got status %d", w.Code)
	}
}

func TestAdminActionRevision(t *testing.T) {
	for _, resource := range []string{"providers", "model-groups", "keys", "keys/rotate"} {
		t.Run(resource, func(t *testing.T) {
			ctx := t.Context()
			store := testStore(t)
			key, group := seedGateway(t, store, "https://one.invalid/v1", "https://two.invalid/v1")
			first, other := group.Routes[0], group.Routes[1]
			call := adminActionClient(t, store)
			listedRevision := func(collection string, id int64) string {
				t.Helper()
				w := call("GET", collection)
				var list struct {
					Items []struct {
						ID       int64
						Revision string
					}
				}
				if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &list) != nil {
					t.Fatalf("listing %s returned status %d", collection, w.Code)
				}
				for _, item := range list.Items {
					if item.ID == id {
						return item.Revision
					}
				}
				return ""
			}

			method, collection, id, suffix := "DELETE", resource, key.ID, ""
			var old string
			var err error
			switch resource {
			case "providers":
				id, suffix = first.ProviderID, "?confirm=true"
				old = listedRevision(collection, id)
				_, err = store.UpdateProvider(ctx, id, ProviderInput{Name: "renamed", Protocol: "openai", BaseURL: first.ProviderBaseURL})
			case "model-groups":
				id = group.ID
				old = listedRevision(collection, id)
				_, err = store.UpdateGroup(ctx, id, "renamed", true, true, []int64{first.ID, other.ID})
			case "keys", "keys/rotate":
				if resource == "keys/rotate" {
					method, collection, suffix = "POST", "keys", "/rotate"
				}
				old = listedRevision(collection, id)
				_, err = store.UpdateKey(ctx, id, KeyInput{Name: "renamed", PermissionMode: "all"})
			}
			if err != nil {
				t.Fatal(err)
			}
			current := listedRevision(collection, id)
			if old == "" || current == "" || old == current {
				t.Fatal("rename did not produce a new revision")
			}
			path := fmt.Sprintf("%s/%d", collection, id)
			act := func(headers ...string) *httptest.ResponseRecorder {
				return call(method, path+suffix, headers...)
			}
			before := mustConfigRevision(t, store)
			checkActionConflict(t, act(old))
			for _, headers := range [][]string{{""}, {"  "}, {current, current}, {current + ", " + current}} {
				if w := act(headers...); w.Code != 400 {
					t.Fatalf("invalid revision headers returned status %d", w.Code)
				}
			}
			if resource == "providers" {
				checkActionConflict(t, call(method, path, old))
				w := call(method, path, current)
				var prompt struct {
					Required bool     `json:"confirmation_required"`
					Groups   []string `json:"affected_groups"`
				}
				if w.Code != 409 || json.Unmarshal(w.Body.Bytes(), &prompt) != nil || !prompt.Required || !slices.Equal(prompt.Groups, []string{group.Name}) {
					t.Fatalf("missing provider confirmation, got status %d", w.Code)
				}
			}
			if mustConfigRevision(t, store) != before {
				t.Fatal("rejected action changed configuration")
			}

			switch resource {
			case "keys/rotate":
				checkConcurrentRotation(t, store, key, group.Name, current, func() *httptest.ResponseRecorder { return act(current) })
				if err := store.DeleteKey(ctx, id); err != nil {
					t.Fatal(err)
				}
			case "providers":
				// The confirmed provider version excludes its changing catalog.
				model, err := store.AddManualModel(ctx, id, "later-model")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := store.CreateRoute(ctx, RouteInput{ProviderModelID: model.ID, Alias: "later-route", Enabled: true, CostType: "free"}); err != nil {
					t.Fatal(err)
				}
			}
			if method == "DELETE" {
				if w := act(current); w.Code != 204 || listedRevision(collection, id) != "" {
					t.Fatalf("current revision did not delete the record, status %d", w.Code)
				}
			}
			checkActionConflict(t, act(current))
			if resource == "providers" {
				got, err := store.Group(ctx, group.ID)
				if err != nil || len(got.Routes) != 1 || got.Routes[0].ID != other.ID {
					t.Fatal("provider deletion did not preserve the group and unrelated route")
				}
				var models, routes int
				if err := store.db.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM provider_models), (SELECT count(*) FROM routes)").Scan(&models, &routes); err != nil || models != 1 || routes != 1 {
					t.Fatal("provider deletion did not cascade to every model and route")
				}
			}
		})
	}
}

func checkConcurrentRotation(t *testing.T, store *Store, key DownstreamKey, model, revision string, rotate func() *httptest.ResponseRecorder) {
	t.Helper()
	ctx := t.Context()
	last := time.Now().Truncate(time.Millisecond)
	// The fixture renamed the key. Authenticate the request against the
	// renamed record, keeping the original plaintext for the rotation check.
	active, err := store.AuthenticateKey(ctx, key.DisplayPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ReserveRequest(ctx, active, model, "before-rotate", last); err != nil {
		t.Fatal(err)
	}
	store.EndRequest("before-rotate")
	start := make(chan struct{})
	results := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() {
			<-start
			results <- rotate()
		}()
	}
	close(start)
	a, b := <-results, <-results
	if a.Code != 200 {
		a, b = b, a
	}
	var saved struct {
		Key    DownstreamKey
		Secret string
	}
	if a.Code != 200 || json.Unmarshal(a.Body.Bytes(), &saved) != nil || saved.Secret == "" || saved.Key.ID != key.ID || saved.Key.Revision == "" || saved.Key.Revision == revision {
		t.Fatalf("missing successful rotation or new revision, status %d", a.Code)
	}
	if saved.Key.LastUsedAt == nil || !saved.Key.LastUsedAt.Equal(last) {
		t.Fatal("rotation lost the most recent use")
	}
	checkActionConflict(t, b)
	checkActionConflict(t, rotate())
	if _, err := store.AuthenticateKey(ctx, key.DisplayPrefix); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("rotation did not invalidate the old secret")
	}
	if got, err := store.AuthenticateKey(ctx, saved.Secret); err != nil || got.ID != key.ID || got.editToken() != saved.Key.Revision {
		t.Fatal("stale rotation invalidated the winning key or changed its revision")
	}
}

func TestAdminActionRevisionRotateRollback(t *testing.T) {
	ctx := t.Context()
	store := testStore(t)
	key, _ := seedGateway(t, store, "https://one.invalid/v1", "https://two.invalid/v1")
	prev, err := store.Key(ctx, key.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Make only the post-update read fail. A separate autocommit UPDATE
	// would leave the client without a usable secret or readable policy.
	_, err = store.db.ExecContext(ctx, `CREATE TRIGGER break_rotation_read AFTER UPDATE OF token_hash ON downstream_keys
		BEGIN UPDATE downstream_keys SET reasoning_policy_json='{' WHERE id=NEW.id; END`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.rotateKeyIfCurrent(ctx, key.ID, "synthetic-rotation", editRevision(prev.editToken()))
	var syntax *json.SyntaxError
	if !errors.As(err, &syntax) {
		t.Fatal("expected policy readback to fail after the write")
	}
	if got, err := store.AuthenticateKey(ctx, key.DisplayPrefix); err != nil || got.editToken() != prev.editToken() {
		t.Fatal("failed rotation changed the old secret or its configuration")
	}
}

func TestAdminActionRevisionLegacy(t *testing.T) {
	store := testStore(t)
	key, group := seedGateway(t, store, "https://one.invalid/v1", "https://two.invalid/v1")
	call := adminActionClient(t, store)
	keyPath := fmt.Sprintf("keys/%d", key.ID)
	if w := call("POST", keyPath+"/rotate"); w.Code != 200 {
		t.Fatalf("legacy rotation returned status %d", w.Code)
	}
	for _, path := range []string{keyPath, fmt.Sprintf("providers/%d?confirm=true", group.Routes[0].ProviderID), fmt.Sprintf("model-groups/%d", group.ID)} {
		if w := call("DELETE", path); w.Code != 204 {
			t.Fatalf("legacy deletion of %s returned status %d", path, w.Code)
		}
	}
}

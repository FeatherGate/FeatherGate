package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type mutateBeforeRead struct {
	io.Reader
	once   sync.Once
	change func()
}

func (r *mutateBeforeRead) Read(p []byte) (int, error) {
	r.once.Do(r.change)
	return r.Reader.Read(p)
}

func TestAuthSnapshotChangesBeforeReservation(t *testing.T) {
	for _, op := range []string{"rotate", "disable", "delete", "permissions", "import", "responses"} {
		t.Run(op, func(t *testing.T) {
			var calls atomic.Int32
			app, key, _ := loopbackApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(502)
			}))
			s := app.store
			ctx := t.Context()
			// Two updates in the same millisecond, or a clock correction, must
			// never reuse the version a request read before its upload.
			if _, err := s.DB().ExecContext(ctx, "UPDATE downstream_keys SET updated_at=? WHERE id=?", time.Now().Add(time.Hour).UnixMilli(), key.ID); err != nil {
				t.Fatal(err)
			}
			before, err := s.AuthenticateKey(ctx, key.DisplayPrefix)
			if err != nil {
				t.Fatal(err)
			}
			path, body := loopbackEndpoint, keepAliveChatBody
			if op == "responses" {
				path = "/v1/responses"
				body = `{"model":"route-1","input":"test"}`
			}
			req := httptest.NewRequest("POST", path, strings.NewReader(body))
			req.Host = app.cfg.APIHost
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+key.DisplayPrefix)
			mutated := false
			req.Body = io.NopCloser(&mutateBeforeRead{Reader: strings.NewReader(body), change: func() {
				mutated = true
				var err error
				switch op {
				case "rotate", "responses":
					_, err = s.RotateKey(ctx, key.ID, "new-synthetic-value")
				case "disable":
					_, err = s.UpdateKey(ctx, key.ID, KeyInput{Name: key.Name, Enabled: boolp(false)})
				case "delete":
					err = s.DeleteKey(ctx, key.ID)
				case "permissions":
					_, err = s.UpdateKey(ctx, key.ID, KeyInput{Name: key.Name, PermissionMode: "selected", AllowedModels: []string{"route-1"}})
				case "import":
					doc := configDocument{Version: 1, Keys: []KeyInput{{Name: key.Name, PermissionMode: "selected", AllowedModels: []string{"route-2"}}}}
					_, err = s.applyConfigImport(ctx, mustImportRevision(t, s, doc), doc, map[string]string{"key:" + key.Name: "import"}, false)
				}
				if err != nil {
					t.Fatal(err)
				}
			}})
			w := httptest.NewRecorder()
			app.Handler().ServeHTTP(w, req)
			if !mutated || w.Code != 401 || !strings.Contains(w.Body.String(), "invalid_api_key") || calls.Load() != 0 {
				t.Errorf("%s: status=%d calls=%d changed=%v", op, w.Code, calls.Load(), mutated)
			}
			var count int
			if err := s.db.QueryRow("SELECT count(*) FROM request_logs").Scan(&count); err != nil || count != 0 {
				t.Fatalf("stale request recorded: n=%d err=%v", count, err)
			}
			if op != "delete" {
				current, err := s.Key(ctx, key.ID)
				if err != nil || !current.UpdatedAt.After(before.UpdatedAt) {
					t.Fatalf("version not advanced after %s: %v", op, err)
				}
			}
		})
	}
}

func TestAuthSnapshotPermissionsAndDormantList(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	allowed := []string{"a\"quoted", "b,comma", "模型"}
	key, err := s.CreateKey(ctx, KeyInput{Name: "example", PermissionMode: "all", AllowedModels: allowed}, "temporary-fixture")
	if err != nil {
		t.Fatal(err)
	}
	auth, err := s.AuthenticateKey(ctx, "temporary-fixture")
	if err != nil || !KeyAllowsModel(auth, "other") || len(auth.AllowedModels) != 0 {
		t.Fatal("all mode should not consult inactive permissions")
	}
	stored, err := s.Key(ctx, key.ID)
	if err != nil || !slices.Equal(allowed, stored.AllowedModels) {
		t.Fatalf("admin lost dormant permissions: %v", err)
	}
	if _, err = s.UpdateKey(ctx, key.ID, KeyInput{Name: key.Name, PermissionMode: "selected", AllowedModels: allowed}); err != nil {
		t.Fatal(err)
	}
	auth, err = s.AuthenticateKey(ctx, "temporary-fixture")
	if err != nil || KeyAllowsModel(auth, "other") || !slices.Equal(auth.AllowedModels, allowed) {
		t.Fatalf("incorrect selected permissions: %v", err)
	}
	auth.AllowedModels[0] = "mutated"
	if got, err := s.AuthenticateKey(ctx, "temporary-fixture"); err != nil || !slices.Equal(got.AllowedModels, allowed) {
		t.Fatal("reused mutable permissions")
	}
	if _, err := s.AuthenticateKey(ctx, "bad-fixture"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("unknown key accepted")
	}
}

func TestAuthSnapshotSingleStatement(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	k, err := s.CreateKey(ctx, KeyInput{Name: "first", PermissionMode: "selected", AllowedModels: []string{"first"}}, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wrote := make(chan struct{})
	defer func() { cancel(); wg.Wait() }()
	wg.Go(func() {
		for i := 0; cancelCtx.Err() == nil; i++ {
			name := fmt.Sprint(i % 2)
			if _, err := s.UpdateKey(ctx, k.ID, KeyInput{Name: name, PermissionMode: "selected", AllowedModels: []string{name}}); err != nil {
				t.Error(err)
				if i == 0 {
					close(wrote)
				}
				return
			}
			if i == 0 {
				close(wrote)
			}
		}
	})
	<-wrote
	for i := 0; i < 400; i++ {
		current, err := s.AuthenticateKey(ctx, "fixture")
		if err != nil || len(current.AllowedModels) != 1 || current.Name != current.AllowedModels[0] {
			t.Fatalf("mixed authorization snapshot: %v", err)
		}
	}
}

func TestAuthSnapshotPlaygroundBorrowing(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	k, err := s.CreateKey(ctx, KeyInput{Name: "borrowed", PermissionMode: "all"}, "borrowed-fixture")
	if err != nil {
		t.Fatal(err)
	}
	current, err := s.UpdateKey(ctx, k.ID, KeyInput{Name: k.Name, PermissionMode: "selected", AllowedModels: []string{"one"}})
	if err != nil {
		t.Fatal(err)
	}
	var api *APIError
	if err = s.reservePlaygroundRequest(ctx, "one", "stale", time.Now(), &k); !errors.As(err, &api) || api.Status != 409 || api.Code != "config_conflict" {
		t.Fatal("accepted outdated playground policy")
	}
	if err = s.reservePlaygroundRequest(ctx, "one", "ok", time.Now(), &current); err != nil {
		t.Fatal(err)
	}
	s.EndRequest("ok")
	var n int
	if err = s.db.QueryRowContext(ctx, `SELECT count(*) FROM request_logs WHERE source='playground' AND downstream_key_id IS NULL`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("unexpected playground reservations: %d, %v", n, err)
	}
}

package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	s, err := OpenStore(filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	hash, err := HashPassword("Correct-Horse-Battery-Staple-9!")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.CreateAdminIfMissing(context.Background(), hash); err != nil {
		t.Fatal(err)
	}
	return s
}
func boolp(v bool) *bool { return &v }

func TestOpenStorePreservesExistingParentPermissions(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "existing-parent")
	if err := os.Mkdir(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := OpenStore(filepath.Join(parent, "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(parent)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o755 {
		t.Fatalf("OpenStore changed existing parent permissions to %04o", got)
	}
}

func TestPasswordHash(t *testing.T) {
	h, err := HashPassword("Correct-Horse-Battery-Staple-9!")
	if err != nil {
		t.Fatal(err)
	}
	if !VerifyPassword(h, "Correct-Horse-Battery-Staple-9!") {
		t.Fatal("correct password rejected")
	}
	if VerifyPassword(h, "wrong-password-value") {
		t.Fatal("wrong password accepted")
	}
}

func TestModelSyncMissingAndRecovery(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	p, err := s.CreateProvider(ctx, ProviderInput{Name: "mock", Protocol: "openai", BaseURL: "https://example.com/v1", APIKey: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	present := DiscoveryResult{Authoritative: true, HTTPStatus: 200, Models: []DiscoveredModel{{ID: "model-a", Metadata: json.RawMessage(`{"id":"model-a"}`), Capabilities: Capabilities{Chat: "unknown", Streaming: "unknown", Tools: "unknown", Reasoning: "unknown"}}}}
	if err = s.ApplyDiscovery(ctx, p, present, "test", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	models, err := s.ListProviderModels(ctx, p.ID)
	if err != nil || len(models) != 1 {
		t.Fatalf("models=%v err=%v", models, err)
	}
	route, err := s.CreateRoute(ctx, RouteInput{ProviderModelID: models[0].ID, Alias: "route-a", Enabled: true, PublicVisible: true, CostType: "free", Capabilities: Capabilities{Chat: "supported", Streaming: "supported", Tools: "unknown", Reasoning: "unknown"}})
	if err != nil {
		t.Fatal(err)
	}
	failed := DiscoveryResult{Authoritative: false, HTTPStatus: 500}
	if err = s.ApplyDiscovery(ctx, p, failed, "test", time.Now(), io.ErrUnexpectedEOF); err != nil {
		t.Fatal(err)
	}
	models, _ = s.ListProviderModels(ctx, p.ID)
	if models[0].MissingStreak != 0 {
		t.Fatal("failed discovery incremented missing streak")
	}
	absent := DiscoveryResult{Authoritative: true, HTTPStatus: 200}
	for i := 1; i <= 3; i++ {
		if err = s.ApplyDiscovery(ctx, p, absent, "test", time.Now(), nil); err != nil {
			t.Fatal(err)
		}
		models, _ = s.ListProviderModels(ctx, p.ID)
		if models[0].MissingStreak != i {
			t.Fatalf("missing streak=%d want %d", models[0].MissingStreak, i)
		}
	}
	route, _ = s.Route(ctx, route.ID)
	if route.Available {
		t.Fatal("route stayed available after three authoritative misses")
	}
	if err = s.ApplyDiscovery(ctx, p, present, "test", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	route, _ = s.Route(ctx, route.ID)
	if !route.Available {
		t.Fatal("route did not recover")
	}
	models, _ = s.ListProviderModels(ctx, p.ID)
	if models[0].MissingStreak != 0 {
		t.Fatal("missing streak did not reset")
	}
}

func seedGateway(t testing.TB, s *Store, base1, base2 string) (DownstreamKey, ModelGroup) {
	t.Helper()
	ctx := context.Background()
	create := func(name, base, alias string) Route {
		p, err := s.CreateProvider(ctx, ProviderInput{Name: name, Protocol: "openai", BaseURL: base, APIKey: "upstream-secret"})
		if err != nil {
			t.Fatal(err)
		}
		m, err := s.AddManualModel(ctx, p.ID, "upstream-model")
		if err != nil {
			t.Fatal(err)
		}
		r, err := s.CreateRoute(ctx, RouteInput{ProviderModelID: m.ID, Alias: alias, Enabled: true, PublicVisible: true, CostType: "free", Capabilities: Capabilities{Chat: "supported", Streaming: "supported", Tools: "supported", Reasoning: "supported"}})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	r1 := create("p1", base1, "route-1")
	r2 := create("p2", base2, "route-2")
	g, err := s.CreateGroup(ctx, "general-chat", []int64{r1.ID, r2.ID}, true)
	if err != nil {
		t.Fatal(err)
	}
	plain := "sk-gw-test-secret-value-123456789"
	k, err := s.CreateKey(ctx, KeyInput{Name: "test", Enabled: boolp(true), PermissionMode: "all"}, plain)
	if err != nil {
		t.Fatal(err)
	}
	k.DisplayPrefix = plain
	return k, g
}

func testServer(t testing.TB, s *Store) *Server {
	t.Helper()
	cfg := Config{ListenAddr: "127.0.0.1:8080", DatabasePath: s.Path(), APIHost: "api.example.invalid", AdminHost: "admin.example.invalid", Version: "test", StartedAt: time.Now()}
	a := NewAdapterRegistry(NewOpenAIAdapter(), NewAnthropicAdapter(), NewGeminiAdapter())
	srv, err := NewServer(cfg, s, a, true, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.CloseUpstreams)
	return srv
}

func request(handler http.Handler, method, path, host, token string, body []byte) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	r.Host = host
	r.RemoteAddr = "127.0.0.1:32123"
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func TestHostIsolationAndHealth(t *testing.T) {
	s := testStore(t)
	srv := testServer(t, s)
	w := request(srv.Handler(), "GET", "/health", "127.0.0.1:8080", "", nil)
	if w.Code != 200 {
		t.Fatalf("local health=%d", w.Code)
	}
	w = request(srv.Handler(), "GET", "/health", "api.example.invalid", "", nil)
	if w.Code != 404 {
		t.Fatalf("public health=%d", w.Code)
	}
	w = request(srv.Handler(), "GET", "/admin/api/providers", "api.example.invalid", "", nil)
	if w.Code != 404 {
		t.Fatalf("admin path on api host=%d", w.Code)
	}
	w = request(srv.Handler(), "GET", "/v1/models", "admin.example.invalid", "", nil)
	if w.Code != 404 {
		t.Fatalf("api path on admin host=%d", w.Code)
	}
}

func TestAPIAuthAndModels(t *testing.T) {
	s := testStore(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }))
	defer up.Close()
	k, _ := seedGateway(t, s, up.URL+"/one/v1", up.URL+"/two/v1")
	srv := testServer(t, s)
	w := request(srv.Handler(), "GET", "/v1/models", "api.example.invalid", "", nil)
	if w.Code != 401 {
		t.Fatalf("no key=%d", w.Code)
	}
	w = request(srv.Handler(), "GET", "/v1/models", "api.example.invalid", "sk-gw-wrong", nil)
	if w.Code != 401 {
		t.Fatalf("wrong key=%d", w.Code)
	}
	w = request(srv.Handler(), "GET", "/v1/models", "api.example.invalid", k.DisplayPrefix, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "general-chat") {
		t.Fatalf("models code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestFallbackStatuses(t *testing.T) {
	for _, status := range []int{401, 429, 500} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			s := testStore(t)
			var second atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/one/") {
					http.Error(w, "failure", status)
					return
				}
				second.Add(1)
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"id":"ok","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"fallback-ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7}}`)
			}))
			defer up.Close()
			k, _ := seedGateway(t, s, up.URL+"/one/v1", up.URL+"/two/v1")
			srv := testServer(t, s)
			body := []byte(`{"model":"general-chat","messages":[{"role":"user","content":"hello"}]}`)
			w := request(srv.Handler(), "POST", "/v1/chat/completions", "api.example.invalid", k.DisplayPrefix, body)
			if w.Code != 200 || !strings.Contains(w.Body.String(), "fallback-ok") || second.Load() != 1 {
				t.Fatalf("code=%d second=%d body=%s", w.Code, second.Load(), w.Body.String())
			}
		})
	}
}

func TestAllRoutesFailed(t *testing.T) {
	s := testStore(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "bad", 500) }))
	defer up.Close()
	k, _ := seedGateway(t, s, up.URL+"/one/v1", up.URL+"/two/v1")
	srv := testServer(t, s)
	body := []byte(`{"model":"general-chat","messages":[{"role":"user","content":"hello"}]}`)
	w := request(srv.Handler(), "POST", "/v1/chat/completions", "api.example.invalid", k.DisplayPrefix, body)
	if w.Code != 500 || !strings.Contains(w.Body.String(), "all_routes_failed") {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestStreamingFallbackBeforeFirstEvent(t *testing.T) {
	s := testStore(t)
	var second atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/one/") {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			time.Sleep(1200 * time.Millisecond)
			return
		}
		second.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"stream-ok\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer up.Close()
	k, g := seedGateway(t, s, up.URL+"/one/v1", up.URL+"/two/v1")
	first := g.Routes[0]
	one := 1
	first.FirstTokenTimeoutSec = &one
	if _, err := s.UpdateRoute(context.Background(), first.ID, RouteInput{ProviderModelID: first.ProviderModelID, Alias: first.Alias, Enabled: true, PublicVisible: true, CostType: first.CostType, Capabilities: first.Capabilities, FirstTokenTimeoutSec: &one}); err != nil {
		t.Fatal(err)
	}
	srv := testServer(t, s)
	body := []byte(`{"model":"general-chat","stream":true,"messages":[{"role":"user","content":"hello"}]}`)
	w := request(srv.Handler(), "POST", "/v1/chat/completions", "api.example.invalid", k.DisplayPrefix, body)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "stream-ok") || second.Load() != 1 {
		t.Fatalf("code=%d second=%d body=%s", w.Code, second.Load(), w.Body.String())
	}
}

func TestNoFallbackAfterStreamCommit(t *testing.T) {
	s := testStore(t)
	var second atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if strings.HasPrefix(r.URL.Path, "/one/") {
			io.WriteString(w, "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"}}]}\n\n")
			return
		}
		second.Add(1)
		io.WriteString(w, "data: {\"id\":\"c2\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"must-not-appear\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer up.Close()
	k, _ := seedGateway(t, s, up.URL+"/one/v1", up.URL+"/two/v1")
	srv := testServer(t, s)
	body := []byte(`{"model":"general-chat","stream":true,"messages":[{"role":"user","content":"hello"}]}`)
	w := request(srv.Handler(), "POST", "/v1/chat/completions", "api.example.invalid", k.DisplayPrefix, body)
	if !strings.Contains(w.Body.String(), "partial") || strings.Contains(w.Body.String(), "must-not-appear") || second.Load() != 0 {
		t.Fatalf("second=%d body=%s", second.Load(), w.Body.String())
	}
}

func TestKeySlidingRPMAndRotate(t *testing.T) {
	s := testStore(t)
	plain := "sk-gw-limit-old-secret"
	one := 1
	k, err := s.CreateKey(context.Background(), KeyInput{Name: "limited", Enabled: boolp(true), PermissionMode: "all", RPMLimit: &one}, plain)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err = s.ReserveRequest(context.Background(), k, "m", "req-one", now); err != nil {
		t.Fatal(err)
	}
	if err = s.ReserveRequest(context.Background(), k, "m", "req-two", now.Add(time.Second)); err == nil {
		t.Fatal("second request was not rate limited")
	}
	newPlain := "sk-gw-limit-new-secret"
	if _, err = s.RotateKey(context.Background(), k.ID, newPlain); err != nil {
		t.Fatal(err)
	}
	if _, err = s.AuthenticateKey(context.Background(), plain); err == nil {
		t.Fatal("old key still authenticates")
	}
	if _, err = s.AuthenticateKey(context.Background(), newPlain); err != nil {
		t.Fatal("rotated key rejected")
	}
}

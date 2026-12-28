package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FeatherGate/FeatherGate/internal/admission"
)

type memoryBrokenReader struct{}

func (memoryBrokenReader) Read([]byte) (int, error) {
	return 0, errors.New("synthetic read failure")
}

type memorySpyReader struct{ reads atomic.Int32 }

func (r *memorySpyReader) Read([]byte) (int, error) { r.reads.Add(1); return 0, io.EOF }
func memoryHandlerFixture(t *testing.T, mib int64) (*Store, *Server, string) {
	t.Helper()
	store := testStore(t)
	server := testServer(t, store)
	useMemoryLimit(t, server, mib)
	token := "sk-gw-" + newRequestID()
	enabled := true
	_, err := store.CreateKey(context.Background(), KeyInput{Name: "resource-synthetic", Enabled: &enabled, PermissionMode: "all"}, token)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AuthenticateKey(context.Background(), token); err != nil {
		t.Fatalf("fixture key cannot authenticate: %v", err)
	}
	return store, server, token
}
func memoryChatRequest(raw []byte, token string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
	r.Header.Set("Content-Type", "application/json")
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	return r
}
func memoryAssertReleased(t *testing.T, s *Server) {
	t.Helper()
	if c := s.memory.Snapshot(); c.Active != 0 || c.Waiting != 0 || c.CommittedBytes != 0 {
		t.Fatalf("admission leak: %+v", c)
	}
}
func TestMemoryHandlerAuthBeforeAdmissionAndBody(t *testing.T) {
	_, s, token := memoryHandlerFixture(t, 128)
	held, err := s.memory.Begin(t.Context(), admission.Execute, admission.Plan{Growth: 58 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	s.memory.SetLimit(64)
	for _, auth := range []string{"", token} {
		spy := &memorySpyReader{}
		r := memoryChatRequest(nil, auth)
		r.Body = io.NopCloser(spy)
		w := httptest.NewRecorder()
		s.chatCompletions(w, r)
		want := 401
		if auth != "" {
			want = 503
		}
		if w.Code != want || spy.reads.Load() != 0 {
			t.Fatalf("auth/read precedence status%d reads%d", w.Code, spy.reads.Load())
		}
		if want == 503 && w.Header().Get("Retry-After") != "1" {
			t.Fatal("read capacity response lacks Retry-After")
		}
	}
}
func TestMemoryHandlerEarlyFailuresRelease(t *testing.T) {
	cases := []struct {
		name   string
		raw    string
		status int
		broken bool
	}{
		{"read", "", 400, true}, {"malformed", "{\"model\":", 400, false},
		{"decode", "{\"model\":\"missing\",\"messages\":\"wrong\"}", 400, false},
		{"empty", "{\"model\":\"missing\",\"messages\":[]}", 400, false},
		{"role", "{\"model\":\"missing\",\"messages\":[{\"role\":\"bad\",\"content\":\"x\"}]}", 400, false},
		{"unknown-model", "{\"model\":\"resource-missing\",\"messages\":[{\"role\":\"user\",\"content\":\"x\"}]}", 404, false},
		{"resource", "{\"model\":\"missing\",\"messages\":[{}],\"unknown\":[" + strings.Repeat("{},", 49999) + "{}]}", 413, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, s, token := memoryHandlerFixture(t, 32)
			r := memoryChatRequest([]byte(tc.raw), token)
			if tc.broken {
				r.Body = io.NopCloser(memoryBrokenReader{})
			}
			w := httptest.NewRecorder()
			s.chatCompletions(w, r)
			if w.Code != tc.status {
				t.Fatalf("status%d expected%d", w.Code, tc.status)
			}
			memoryAssertReleased(t, s)
		})
	}
}
func TestMemoryHandlerRaisedBudgetIsNotOverridden(t *testing.T) {
	raw := []byte("{\"model\":\"resource-missing\",\"messages\":[{\"role\":\"user\",\"content\":\"x\"}],\"extension\":[" + strings.Repeat("{},", 350000) + "{}]}")
	_, s, token := memoryHandlerFixture(t, 128)
	before := httptest.NewRecorder()
	s.chatCompletions(before, memoryChatRequest(raw, token))
	if before.Code != 413 || memoryResponseCode(before.Body.Bytes()) != "request_too_complex" {
		t.Fatal("complex body should not be materialized")
	}
	s.memory.SetLimit(512)
	w := httptest.NewRecorder()
	s.chatCompletions(w, memoryChatRequest(raw, token))
	if w.Code != 404 {
		t.Fatalf("custom budget shadowed or decode failed:status%d", w.Code)
	}
	memoryAssertReleased(t, s)
}
func memoryRouteFixture(t *testing.T, store *Store, endpoint string) Route {
	t.Helper()
	provider, route := nativeHandlerRoute(t, store, "resource-chat-loopback")
	_, err := store.UpdateProvider(context.Background(), provider.ID, ProviderInput{Name: provider.Name, Protocol: provider.Protocol, BaseURL: endpoint, APIKey: "synthetic", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	route, err = store.UpdateRoute(context.Background(), route.ID, RouteInput{
		ProviderModelID: route.ProviderModelID, Alias: route.Alias, Enabled: true, PublicVisible: true, CostType: "free",
		Capabilities: Capabilities{Chat: "supported", Streaming: "supported", Tools: "supported", Reasoning: "supported"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return route
}
func TestMemoryHandlerUpstreamAndWriteFailuresRelease(t *testing.T) {
	for _, writeFailure := range []bool{false, true} {
		t.Run(map[bool]string{false: "upstream", true: "write"}[writeFailure], func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("Content-Type", "application/json")
				if !writeFailure {
					w.WriteHeader(502)
					_, _ = w.Write([]byte("{\"error\":{\"message\":\"synthetic failure\"}}"))
					return
				}
				_, _ = w.Write([]byte("{\"id\":\"synthetic\",\"object\":\"chat.completion\",\"choices\":[{\"index\":0,\"message\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1,\"total_tokens\":2}}"))
			}))
			defer upstream.Close()
			store, s, token := memoryHandlerFixture(t, 128)
			route := memoryRouteFixture(t, store, upstream.URL)
			raw, _ := json.Marshal(map[string]any{"model": route.Alias, "messages": []any{map[string]any{"role": "user", "content": "x"}}})
			var writer http.ResponseWriter = httptest.NewRecorder()
			if writeFailure {
				writer = &memoryFailWriter{header: make(http.Header)}
			}
			s.chatCompletions(writer, memoryChatRequest(raw, token))
			if calls.Load() == 0 {
				if recorder, ok := writer.(*httptest.ResponseRecorder); ok {
					t.Fatalf("synthetic upstream was not reached: status%d code%s", recorder.Code, memoryResponseCode(recorder.Body.Bytes()))
				}
				t.Fatal("synthetic upstream was not reached")
			}
			memoryAssertReleased(t, s)
		})
	}
}

type memoryFailWriter struct{ header http.Header }

func (w *memoryFailWriter) Header() http.Header { return w.header }
func (*memoryFailWriter) WriteHeader(int)       {}
func (*memoryFailWriter) Write([]byte) (int, error) {
	return 0, errors.New("synthetic write failure")
}
func (*memoryFailWriter) Flush() {}
func TestMemoryHandlerStreamHoldsBudgetThroughCompletionAndCancel(t *testing.T) {
	for _, cancelClient := range []bool{false, true} {
		t.Run(map[bool]string{false: "completion", true: "cancel"}[cancelClient], func(t *testing.T) {
			entered := make(chan struct{}, 1)
			finish := make(chan struct{})
			var finishOnce sync.Once
			stop := func() { finishOnce.Do(func() { close(finish) }) }
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte("data: {\"id\":\"synthetic\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"x\"},\"finish_reason\":null}]}\n\n"))
				w.(http.Flusher).Flush()
				select {
				case entered <- struct{}{}:
				default:
				}
				select {
				case <-finish:
				case <-r.Context().Done():
				}
				_, _ = w.Write([]byte("data: [DONE]\n\n"))
			}))
			defer upstream.Close()
			defer stop()
			store, s, token := memoryHandlerFixture(t, 128)
			route := memoryRouteFixture(t, store, upstream.URL)
			raw, _ := json.Marshal(map[string]any{"model": route.Alias, "stream": true, "messages": []any{map[string]any{"role": "user", "content": "x"}}})
			firstWriter := httptest.NewRecorder()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan struct{})
			go func() {
				defer close(done)
				s.chatCompletions(firstWriter, memoryChatRequest(raw, token).WithContext(ctx))
			}()
			select {
			case <-entered:
			case <-time.After(2 * time.Second):
				select {
				case <-done:
					t.Fatalf("stream exited early:status%d code%s", firstWriter.Code, memoryResponseCode(firstWriter.Body.Bytes()))
				default:
					t.Fatal("stream did not reach loopback upstream")
				}
			}
			waitMemory(t, func() bool {
				m := s.memory.Snapshot()
				return m.Uploading == 0 && m.Decoding == 0 && m.Executing == 1 && m.ReservedBytes > 0
			})
			held, err := s.memory.Begin(t.Context(), admission.Execute, admission.Plan{Growth: 58 << 20})
			if err != nil {
				t.Fatal(err)
			}
			defer held.Release()
			s.memory.SetLimit(64)
			second := httptest.NewRecorder()
			s.chatCompletions(second, memoryChatRequest(raw, token))
			if second.Code != 503 || second.Header().Get("Retry-After") != "1" {
				t.Fatalf("held stream failed to enforce memory pressure:status%d", second.Code)
			}
			if snapshot := s.memory.Snapshot(); snapshot.Active != 2 || snapshot.Executing != 2 || snapshot.ReservedBytes <= 58<<20 {
				t.Fatalf("active stream lost its reservation: %+v", snapshot)
			}
			held.Release()
			if cancelClient {
				cancel()
			} else {
				stop()
			}
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("stream handler did not finish")
			}
			memoryAssertReleased(t, s)
		})
	}
}

func memoryResponseCode(raw []byte) string {
	var response struct{ Error struct{ Code string } }
	_ = json.Unmarshal(raw, &response)
	return response.Error.Code
}

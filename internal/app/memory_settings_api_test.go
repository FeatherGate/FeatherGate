package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FeatherGate/FeatherGate/internal/admission"
	"github.com/mattn/go-sqlite3"
)

const memorySettingsPath = "/admin/api/settings"
const memoryStatusPath = "/admin/api/system/memory"

// Exercise the real admin mux, including session validation and CSRF.
func memorySettingsSession(t *testing.T, s *Server) {
	t.Helper()
	admin, err := s.store.Admin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.CreateSession(t.Context(), playgroundSSESession, playgroundSSECSRF, admin.SessionEpoch, "127.0.0.1", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
}

func memoryAdminCall(s *Server, path, body string) *httptest.ResponseRecorder {
	method := http.MethodGet
	if body != "" {
		method = http.MethodPatch
	}
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Host = s.cfg.AdminHost
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: playgroundSSESession})
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "https://"+r.Host)
		r.Header.Set("X-CSRF-Token", playgroundSSECSRF)
		r.AddCookie(&http.Cookie{Name: csrfCookie, Value: playgroundSSECSRF})
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

type memorySettingsReply struct {
	Limit    *int64             `json:"memory_limit_mib"`
	Revision string             `json:"revision"`
	Timeouts map[string]int     `json:"timeouts"`
	Memory   admission.Snapshot `json:"memory"`
}

func memorySettings(t *testing.T, s *Server, patch string, want int64) memorySettingsReply {
	t.Helper()
	w := memoryAdminCall(s, memorySettingsPath, patch)
	var d memorySettingsReply
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &d) != nil || d.Revision == "" || d.Limit == nil || *d.Limit != want || d.Memory.LimitMiB != want || d.Memory.LimitBytes <= 0 || d.Memory.Source == "" {
		t.Fatalf("settings HTTP %d, want %d MiB: %s", w.Code, want, w.Body.String())
	}
	return d
}

func memoryPatch(rev string, mib int64) string {
	return fmt.Sprintf(`{"revision":%q,"memory_limit_mib":%d}`, rev, mib)
}

func memoryStatus(t *testing.T, s *Server) admission.Snapshot {
	t.Helper()
	w := memoryAdminCall(s, memoryStatusPath, "")
	dec := json.NewDecoder(bytes.NewReader(w.Body.Bytes()))
	dec.DisallowUnknownFields() // Never expose host paths, keys or request details.
	var snap admission.Snapshot
	if err := dec.Decode(&snap); err != nil || w.Code != 200 || snap.LimitBytes <= 0 || snap.SingleBytes <= 0 ||
		!bytes.Contains(w.Body.Bytes(), []byte(`"pressure_gc":`)) || snap.Source == "" {
		t.Fatalf("memory snapshot HTTP %d: %v", w.Code, err)
	}
	return snap
}

func TestMemorySettingsAuthAndPolling(t *testing.T) {
	store := testStore(t)
	s := testServer(t, store)
	memorySettingsSession(t, s)
	for _, path := range []string{memorySettingsPath, memoryStatusPath} {
		if w := request(s.Handler(), http.MethodGet, path, s.cfg.AdminHost, "", nil); w.Code != 401 {
			t.Fatalf("anonymous %s returned %d", path, w.Code)
		}
	}
	r := httptest.NewRequest(http.MethodPatch, memorySettingsPath, strings.NewReader(`{"memory_limit_mib":64}`))
	r.Host = s.cfg.AdminHost
	r.Header.Set("Origin", "https://"+r.Host)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: playgroundSSESession})
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 403 || !strings.Contains(w.Body.String(), "invalid_csrf") || s.memory.Snapshot().LimitMiB != 0 {
		t.Fatalf("missing CSRF guard: %d", w.Code)
	}

	// Keep one SQLite connection so that the authorizer observes every
	// statement. Use full system status as a positive control.
	db := store.DB()
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var checks atomic.Int32
	err = conn.Raw(func(raw any) error {
		raw.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(op int, name, _, _ string) int {
			if op == sqlite3.SQLITE_PRAGMA && strings.EqualFold(name, "integrity_check") {
				checks.Add(1)
			}
			return sqlite3.SQLITE_OK
		})
		return nil
	})
	conn.Close()
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if got := memoryStatus(t, s); got.LimitMiB != 0 || got.Source == "manual" {
			t.Fatalf("unexpected automatic policy: %+v", got)
		}
	}
	if checks.Load() != 0 {
		t.Fatal("memory polling ran a database integrity check")
	}
	if w := memoryAdminCall(s, "/admin/api/system/status", ""); w.Code != 200 || checks.Load() == 0 {
		t.Fatalf("full status control failed: HTTP %d checks=%d", w.Code, checks.Load())
	}
}

func TestMemorySettingsAPI(t *testing.T) {
	store := testStore(t)
	s := testServer(t, store)
	memorySettingsSession(t, s)
	first := memorySettings(t, s, "", 0)
	if first.Memory.Source == "manual" {
		t.Fatal("new store is not in automatic mode")
	}
	low := memorySettings(t, s, memoryPatch(first.Revision, 32), 32)
	if low.Memory.SingleBytes <= 0 || low.Memory.SingleBytes > low.Memory.LimitBytes*3/5 || low.Memory.PressureGC != 0 {
		t.Fatalf("incorrect per-request ceiling or unexpected pressure collection: %+v", low.Memory)
	}
	if low.Revision == first.Revision {
		t.Fatal("memory change did not change settings revision")
	}
	legacy := memorySettings(t, s, `{"timeouts":{"connect":18}}`, 32)
	if legacy.Timeouts["connect"] != 18 || legacy.Revision == low.Revision {
		t.Fatal("legacy partial update lost")
	}
	for _, value := range []string{"null", "true", `"64"`, "[]", "{}", "-1", "1", "31", "32.5", "1048577", "9223372036854775808"} {
		patch := fmt.Sprintf(`{"memory_limit_mib":%s,"timeouts":{"connect":27}}`, value)
		if w := memoryAdminCall(s, memorySettingsPath, patch); w.Code != 400 {
			t.Errorf("invalid limit %s returned HTTP %d", value, w.Code)
		}
	}
	if w := memoryAdminCall(s, memorySettingsPath, `{"memory":{"active":11},"memory_limit_mib":64}`); w.Code != 400 {
		t.Fatalf("runtime snapshot was writable: HTTP %d", w.Code)
	}
	if w := memoryAdminCall(s, memorySettingsPath, memoryPatch(low.Revision, 96)); w.Code != 409 || memoryResponseCode(w.Body.Bytes()) != "config_conflict" {
		t.Fatalf("stale write HTTP %d", w.Code)
	}
	unchanged := memorySettings(t, s, "", 32)
	if unchanged.Revision != legacy.Revision || unchanged.Timeouts["connect"] != 18 || memoryStatus(t, s).LimitMiB != 32 {
		t.Fatal("failed patch changed stored or live policy")
	}
	high := memorySettings(t, s, memoryPatch(legacy.Revision, 1048576), 1048576)
	if high.Memory.Clamped != (high.Memory.LimitBytes < 1048576*admission.MiB) {
		t.Fatalf("wrong clamping: %+v", high.Memory)
	}
	auto := memorySettings(t, s, memoryPatch(high.Revision, 0), 0)
	if auto.Memory.Source == "manual" || auto.Revision == high.Revision {
		t.Fatal("explicit zero did not restore automatic sizing")
	}
	useMemoryLimit(t, s, 0) // Keep unrelated process memory out of the activity check.
	saved := memorySettings(t, s, memoryPatch(auto.Revision, 96), 96)
	lease := holdSharedExecution(t, s, admission.MiB)
	active := memorySettings(t, s, "", 96)
	lease.Release()
	if active.Memory.Executing != 1 || active.Revision != saved.Revision {
		t.Fatal("activity not reported or invalidated revision")
	}
	var row string
	if err := store.DB().QueryRowContext(t.Context(), `SELECT value_json FROM settings WHERE key='memory_limit_mib'`).Scan(&row); err != nil || row != "96" {
		t.Fatalf("stored memory policy=%q err=%v", row, err)
	}
	s.CloseUpstreams()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStore(store.Path())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reopened.Close() })
	restarted := testServer(t, reopened)
	got := memorySettings(t, restarted, "", 96)
	if got.Revision != saved.Revision || got.Memory.Active != 0 || got.Memory.PeakActive != 0 || got.Memory.Admitted != 0 || got.Timeouts["connect"] != 18 {
		t.Fatalf("restart lost settings or retained runtime: %+v", got)
	}
}

func TestMemorySettingsConcurrentWriters(t *testing.T) {
	store := testStore(t)
	a, b := testServer(t, store), testServer(t, store)
	memorySettingsSession(t, a)
	rev := memorySettings(t, a, "", 0).Revision
	for i := range 4 {
		ready := make(chan struct{})
		results := make(chan *httptest.ResponseRecorder, 2)
		for j, s := range []*Server{a, b} {
			patch := memoryPatch(rev, int64(64+2*i+j))
			go func() { <-ready; results <- memoryAdminCall(s, memorySettingsPath, patch) }()
		}
		close(ready)
		win, lose := <-results, <-results
		if win.Code == 409 {
			win, lose = lose, win
		}
		var got memorySettingsReply
		if win.Code != 200 || lose.Code != 409 || memoryResponseCode(lose.Body.Bytes()) != "config_conflict" || json.Unmarshal(win.Body.Bytes(), &got) != nil || got.Limit == nil || got.Revision == "" || got.Revision == rev {
			t.Fatalf("expected one committed patch and one conflict, got %d and %d", win.Code, lose.Code)
		}
		rev = got.Revision
		for _, s := range []*Server{a, b} {
			if memorySettings(t, s, "", *got.Limit).Revision != rev || memoryStatus(t, s).LimitMiB != *got.Limit {
				t.Fatal("controllers diverged after concurrent writes")
			}
		}
	}
}

func TestMemorySettingsLiveResponse(t *testing.T) {
	const reply = `{"choices":[{"index":0,"message":{"role":"assistant","content":"complete"},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":1}}`
	const size = 29 << 18
	var calls atomic.Int32
	release := make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	app, key, _ := loopbackApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		if calls.Add(1) == 1 {
			// At the current response allowance this holds 29 MiB across
			// both updates. Pause after headers so the client remains live.
			w.Header().Set("Content-Length", strconv.Itoa(size))
			io.WriteString(w, " ")
			w.(http.Flusher).Flush()
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			io.WriteString(w, strings.Repeat(" ", size-len(reply)-1))
		}
		io.WriteString(w, reply)
	}))
	if _, err := app.store.CreateAdminIfMissing(t.Context(), "synthetic"); err != nil {
		t.Fatal(err)
	}
	memorySettingsSession(t, app)
	m := useMemoryLimit(t, app, 0)
	saved := memorySettings(t, app, `{"memory_limit_mib":128}`, 128)
	server := loopbackServer(t, app.Handler())
	post := func() <-chan error {
		done := make(chan error, 1)
		go func() {
			resp, err := postLoopbackChat(t.Context(), server, key.DisplayPrefix, `{"model":"general-chat","messages":[{"role":"user","content":"hi"}]}`)
			if err == nil {
				defer resp.Body.Close()
				var raw []byte
				raw, err = io.ReadAll(resp.Body)
				if err == nil && (resp.StatusCode != 200 || !bytes.Contains(raw, []byte(`"content":"complete"`))) {
					err = fmt.Errorf("incomplete reply HTTP %d", resp.StatusCode)
				}
			}
			done <- err
		}()
		return done
	}
	first := post()
	waitMemory(t, func() bool { return m.Snapshot().ReservedBytes >= 28*admission.MiB })
	before := memorySettings(t, app, "", 128)
	if before.Revision != saved.Revision || before.Memory.Executing != 1 {
		t.Fatal("activity changed revision or disappeared")
	}
	low := memorySettings(t, app, memoryPatch(saved.Revision, 32), 32)
	if app.memory != m || low.Memory.CommittedBytes != before.Memory.CommittedBytes || low.Memory.State != "high" || low.Memory.Executing != 1 {
		t.Fatalf("live request changed after lowering target: %+v", low.Memory)
	}
	second := post()
	waitMemory(t, func() bool { return m.Snapshot().Waiting == 1 })
	if status := memoryStatus(t, app); status.Waiting != 1 || status.QueueBytes <= 0 || status.Executing != 1 || calls.Load() != 1 {
		t.Fatalf("second request bypassed pressure: %+v", status)
	}
	raised := memorySettings(t, app, memoryPatch(low.Revision, 128), 128)
	if app.memory != m || raised.Memory.Waiting != 0 || raised.Memory.Waited != 1 {
		t.Fatalf("raise did not wake queue: %+v", raised.Memory)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 || m.Snapshot().Executing < 1 {
		t.Fatal("first generation was displaced or duplicated")
	}
	resume()
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	waitMemory(t, func() bool { return m.Snapshot().Active == 0 })
	snap := memoryStatus(t, app)
	if snap.CommittedBytes != 0 || snap.ResponseBytes != 0 || snap.Admitted != 2 || snap.Rejected != 0 || calls.Load() != 2 || memorySettings(t, app, "", 128).Revision != raised.Revision {
		t.Fatalf("leaked or stale final state: %+v", snap)
	}
	checkSharedAdmission(t, app, 0, 0, 2, 2)
}

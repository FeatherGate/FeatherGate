package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/FeatherGate/FeatherGate/internal/admission"
)

func TestAdminResourceStatus(t *testing.T) {
	store := testStore(t)
	s := testServer(t, store)
	t.Cleanup(s.CloseUpstreams)
	if w := request(s.Handler(), http.MethodGet, "/admin/api/system/status", s.cfg.AdminHost, "", nil); w.Code != http.StatusUnauthorized {
		t.Fatal("metrics exposed anonymously")
	}
	admin, err := store.Admin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const session = "metrics-session"
	if err = store.CreateSession(t.Context(), session, "local", admin.SessionEpoch, "127.0.0.1", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	store.logWriter.waits.Store(7)
	store.logWriter.waitNS.Store(12345999)
	l := useMemoryLimit(t, s, 128)
	ticket, err := l.Begin(t.Context(), admission.Upload, admission.Plan{})
	if err != nil {
		t.Fatal(err)
	}
	defer ticket.Release()
	for phase, want := range []struct{ read, decode, execute int }{{1, 0, 0}, {0, 1, 0}, {0, 0, 1}, {0, 0, 0}} {
		switch phase {
		case 1:
			err = ticket.Update(t.Context(), admission.Decode, admission.Plan{Held: 128 << 10, Growth: admission.MiB})
		case 2:
			err = ticket.Update(t.Context(), admission.Execute, admission.Plan{Held: 128 << 10, Growth: 512 << 10})
		case 3:
			ticket.Release()
		}
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodGet, "/admin/api/system/status", nil)
		r.Host = s.cfg.AdminHost
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: session})
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		var body struct {
			Alloc     uint64 `json:"memory_alloc_bytes"`
			Resources struct {
				Admission admission.Snapshot `json:"admission"`
				SQLite    struct {
					MaxOpen      int    `json:"max_open"`
					LogWaitCount uint64 `json:"log_write_wait_count"`
					LogWaitUS    uint64 `json:"log_write_wait_us"`
				} `json:"sqlite"`
				Goroutines int    `json:"goroutines"`
				Total      uint64 `json:"total_alloc_bytes"`
			} `json:"resources"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Alloc == 0 || body.Resources.Total < body.Alloc ||
			body.Resources.Admission.LimitBytes != 128<<20 || body.Resources.SQLite.MaxOpen != store.DB().Stats().MaxOpenConnections || body.Resources.Goroutines == 0 {
			t.Fatalf("missing resource status: HTTP %d", w.Code)
		}
		if body.Resources.SQLite.LogWaitCount != 7 || body.Resources.SQLite.LogWaitUS != 12345 {
			t.Fatal("missing request-log wait metrics or wrong units", body.Resources.SQLite)
		}
		got := body.Resources.Admission
		if got.LimitMiB != 128 || got.Source != "manual" || got.Active != want.read+want.decode+want.execute ||
			got.Uploading != want.read || got.Decoding != want.decode || got.Executing != want.execute || got.Waiting != 0 ||
			got.ReservedBytes != int64(want.decode)*admission.MiB+int64(want.execute)*(512<<10) || got.CommittedBytes != got.HeldBytes+got.ReservedBytes || got.Admitted != 1 {
			t.Fatalf("wrong server metrics: %+v", got)
		}
	}
}

func TestContentTruncationMeasuresOriginalBytes(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	for _, tc := range []struct {
		name, prompt, answer string
		truncated            int
	}{
		{"exact", "", strings.Repeat("x", 1<<20), 0},
		{"plus-one", "", strings.Repeat("x", 1<<20) + "a", 1},
		{"multibyte", strings.Repeat("x", (1<<20)-1) + "汉", "", 1},
	} {
		if err := s.reservePlaygroundRequest(ctx, "chat", tc.name, time.Now(), nil); err != nil {
			t.Fatal(err)
		}
		err := s.FinishRequest(ctx, RequestRecord{ID: tc.name, Success: true, HTTPStatus: 200, SaveContent: true, PromptJSON: []byte(tc.prompt), ResponseText: tc.answer})
		s.EndRequest(tc.name)
		if err != nil {
			t.Fatal(err)
		}
		var flag int
		if err := s.DB().QueryRowContext(ctx, "SELECT truncated FROM request_contents WHERE request_id=?", tc.name).Scan(&flag); err != nil || flag != tc.truncated {
			t.Fatalf("%s: flag=%d err=%v", tc.name, flag, err)
		}
	}
}

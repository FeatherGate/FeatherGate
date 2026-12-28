package app

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestRequestBodyErrorClassification(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"oversize", fmt.Errorf("wrapped: %w", &http.MaxBytesError{Limit: 10}), 413, "body_too_large"},
		{"socket timeout", fmt.Errorf("wrapped: %w", os.ErrDeadlineExceeded), 408, "request_body_timeout"},
		{"context timeout", context.DeadlineExceeded, 408, "request_body_timeout"},
		{"canceled", context.Canceled, 400, "request_body_canceled"},
		{"truncated", io.ErrUnexpectedEOF, 400, "request_body_read_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := requestBodyAPIError(tc.err)
			if got.Status != tc.status || got.Code != tc.code {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestRequestBodyTimeoutSettings(t *testing.T) {
	store := testStore(t)
	s := testServer(t, store)
	ctx := context.Background()
	if got := s.requestBodyTimeoutSeconds(ctx); got != 300 {
		t.Fatal(got)
	}
	exported, err := s.exportConfig(ctx)
	if err != nil || exported.Settings.Timeouts["request_body"] != 300 {
		t.Fatalf("export: %+v %v", exported.Settings.Timeouts, err)
	}
	update := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("PATCH", "/admin/api/settings", strings.NewReader(body))
		w := httptest.NewRecorder()
		s.adminSettingsUpdate(w, r)
		return w
	}
	for _, seconds := range []int{1, 240, 3600} {
		body := fmt.Sprintf(`{"timeouts":{"request_body":%d,"connect":10,"first_token":60,"total":180},"retention":{"metadata_days":365},"allow_private_upstreams":true}`, seconds)
		if w := update(body); w.Code != 200 {
			t.Fatalf("save: %d %s", w.Code, w.Body.String())
		}
		if got := s.requestBodyTimeoutSeconds(ctx); got != seconds {
			t.Fatalf("got %d want %d", got, seconds)
		}
	}
	if w := update(`{"timeouts":{"connect":10,"first_token":60,"total":180},"retention":{"metadata_days":365},"allow_private_upstreams":true}`); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if got := s.requestBodyTimeoutSeconds(ctx); got != 3600 {
		t.Fatalf("legacy client reset value: %d", got)
	}
	for _, seconds := range []int{0, -1, 3601} {
		body := fmt.Sprintf(`{"timeouts":{"request_body":%d,"connect":10,"first_token":60,"total":180},"retention":{"metadata_days":365}}`, seconds)
		if w := update(body); w.Code != 400 {
			t.Fatalf("accepted invalid %d", seconds)
		}
	}
	if got := s.requestBodyTimeoutSeconds(ctx); got != 3600 {
		t.Fatal("invalid save mutated setting")
	}
	get := httptest.NewRecorder()
	s.adminSettingsGet(get, httptest.NewRequest("GET", "/admin/api/settings", nil))
	var doc settingsDocument
	if err := json.Unmarshal(get.Body.Bytes(), &doc); err != nil || doc.Timeouts["request_body"] != 3600 {
		t.Fatal(get.Body.String())
	}
	for _, tc := range []struct {
		handler http.HandlerFunc
		body    string
	}{
		{s.adminConfigImportPreview, `{"version":1,"settings":{"timeouts":{"request_body":0}}}`},
		{s.adminConfigImportApply, `{"config":{"version":1,"settings":{"timeouts":{"request_body":0}}}}`},
	} {
		w := httptest.NewRecorder()
		tc.handler(w, httptest.NewRequest("POST", "/", strings.NewReader(tc.body)))
		if w.Code != 400 || !strings.Contains(w.Body.String(), "request_body") {
			t.Fatalf("import validation: %d %s", w.Code, w.Body.String())
		}
	}
}

func TestRequestBodyDeadlineHotReload(t *testing.T) {
	store := testStore(t)
	s := testServer(t, store)
	ctx := context.Background()
	set := func(seconds int) {
		t.Helper()
		if err := store.PutSetting(ctx, "timeouts", map[string]int{"request_body": seconds}); err != nil {
			t.Fatal(err)
		}
	}
	set(1)
	httpServer := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, ticket, ok := s.readPublicUpload(w, r, maxPublicChatRequestBytes)
		if !ok {
			return
		}
		defer ticket.Release()
		if r.URL.Path == "/long-model" {
			select {
			case <-time.After(1300 * time.Millisecond):
			case <-r.Context().Done():
				w.WriteHeader(500)
				return
			}
		}
		w.WriteHeader(200)
		_, _ = w.Write([]byte("complete"))
	}))
	// A successful slow upload must override this fallback, not merely change UI.
	httpServer.Config.ReadTimeout = 100 * time.Millisecond
	httpServer.Start()
	defer httpServer.Close()
	upload := func(path string, delay time.Duration, declared int64) (int, string, string) {
		t.Helper()
		conn, err := net.DialTimeout("tcp", httpServer.Listener.Addr().String(), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(6 * time.Second))
		_, err = fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: localhost\r\nContent-Length: %d\r\nContent-Type: application/json\r\nConnection: close\r\n\r\n{", path, declared)
		if err != nil {
			t.Fatal(err)
		}
		if declared == 2 {
			time.Sleep(delay)
			_, _ = conn.Write([]byte("}"))
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(body), resp.Header.Get("Retry-After")
	}
	status, body, retryAfter := upload("/", 1200*time.Millisecond, 2)
	if status != 408 || !strings.Contains(body, "request_body_timeout") || retryAfter != "1" {
		t.Fatalf("timeout: %d %s %s", status, body, retryAfter)
	}
	set(3)
	status, body, _ = upload("/", 1200*time.Millisecond, 2)
	if status != 200 {
		t.Fatalf("hot update not applied: %d %s", status, body)
	}
	set(1)
	status, body, _ = upload("/long-model", 0, 2)
	if status != 200 {
		t.Fatalf("deadline leaked into model processing: %d %s", status, body)
	}
	status, body, _ = upload("/", 0, maxPublicChatRequestBytes+1)
	if status != 413 || !strings.Contains(body, "body_too_large") {
		t.Fatalf("oversize: %d %s", status, body)
	}
}

type uploadReadError struct{ err error }

func (r uploadReadError) Read([]byte) (int, error) { return 0, r.err }
func (r uploadReadError) Close() error             { return nil }

func TestRequestBodyOtherReadErrorNotOversize(t *testing.T) {
	s := testServer(t, testStore(t))
	r := httptest.NewRequest("POST", "/", nil)
	r.Body = uploadReadError{io.ErrUnexpectedEOF}
	w := httptest.NewRecorder()
	if _, ticket, ok := s.readPublicUpload(w, r, maxPublicChatRequestBytes); ok {
		ticket.Release()
		t.Fatal("read failure accepted")
	}
	if w.Code != 400 || !strings.Contains(w.Body.String(), "request_body_read_error") || strings.Contains(w.Body.String(), "body_too_large") {
		t.Fatal(w.Body.String())
	}
}

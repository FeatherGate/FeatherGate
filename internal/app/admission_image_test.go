package app

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/FeatherGate/FeatherGate/internal/admission"
)

func TestImageBudgetAcrossEntrypoints(t *testing.T) {
	for _, tc := range []struct {
		name              string
		limitMiB, busyMiB int64
		status            int
	}{
		{"per-request", 16, 0, 413}, {"aggregate", 128, 74, 503}, {"admitted", 128, 0, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, key := sharedAdmissionServer(t, tc.limitMiB)
			if _, err := app.store.DB().ExecContext(t.Context(), `UPDATE routes SET cost_type='paid',input_price_nano=1000000,output_price_nano=5000000`); err != nil {
				t.Fatal(err)
			}
			// Leave enough room for validation and text but less than the
			// additional image workspace. All aliases must enforce that cost.
			var held *admission.Ticket
			if tc.busyMiB > 0 {
				held = holdSharedExecution(t, app, tc.busyMiB*admission.MiB)
			}
			var calls atomic.Int32
			nativeHandlerTransport(app, func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				if s := app.memory.Snapshot(); s.ReservedBytes < 48*admission.MiB || s.Uploading != 0 || s.Decoding != 0 || s.Executing != 1 {
					t.Errorf("wrong image reservation: %+v", s)
				}
				return nativeHandlerJSON(r, 200, generatedImageFixture(true)), nil
			})
			cases := []struct{ path, option string }{
				{sharedImages, ""}, {loopbackEndpoint, `"modalities":["image"]`},
				{loopbackEndpoint, `"output_modalities":["image"]`}, {sharedPlayground, `"response_modalities":["image"]`},
				{sharedPlayground, `"image_config":{}`},
			}
			var waiting sync.WaitGroup
			for _, test := range cases {
				r := sharedAdmissionRequest(t, app, key, test.path)
				if test.option != "" {
					raw := `{"model":"route-1","messages":[{"role":"user","content":"draw"}],` + test.option + `}`
					if test.path == sharedPlayground {
						envelope, err := json.Marshal(playgroundInput{API: "chat", TargetType: "temporary", BaseURL: "http://127.0.0.1:1/v1", Protocol: ProtocolOpenAI, APIKey: "synthetic", Request: json.RawMessage(raw)})
						if err != nil {
							t.Fatal(err)
						}
						raw = string(envelope)
					}
					r.Body = io.NopCloser(strings.NewReader(raw))
					r.ContentLength = int64(len(raw))
					r.Header.Set("Accept", "application/json")
				}
				run := func() {
					w := httptest.NewRecorder()
					app.Handler().ServeHTTP(w, r)
					code := memoryResponseCode(w.Body.Bytes())
					if w.Code != tc.status || tc.status == 503 && (w.Header().Get("Retry-After") != "1" || code != "request_capacity_unavailable") ||
						tc.status == 413 && (code != "request_too_complex" || w.Header().Get("Retry-After") != "") ||
						tc.status == 200 && !strings.Contains(w.Body.String(), testPNGBase64) {
						t.Errorf("path %s option %s returned %d (%s), want %d", test.path, test.option, w.Code, code, tc.status)
					}
				}
				if tc.status == 503 {
					waiting.Go(run)
				} else {
					run()
				}
			}
			waiting.Wait()
			if held != nil {
				held.Release()
			}
			s := app.memory.Snapshot()
			if tc.status == 503 && s.Rejected != uint64(len(cases)) || tc.status == 413 && s.TooLarge != uint64(len(cases)) {
				t.Fatalf("incorrect image refusals: %+v", s)
			}
			want := 0
			if tc.status == 200 {
				want = len(cases)
				// Three public calls use the paid route. The two temporary
				// Playground requests have no configured price.
				var billed int
				err := app.store.DB().QueryRowContext(t.Context(), `SELECT count(*) FROM request_logs WHERE actual_route_alias='route-1'
					AND usage_quality='real' AND input_tokens=8 AND output_tokens=1300 AND cost_nano=6508`).Scan(&billed)
				if err != nil || billed != 3 {
					t.Fatalf("billed images=%d want=3 err=%v", billed, err)
				}
			}
			if int(calls.Load()) != want {
				t.Errorf("image attempts %d want %d", calls.Load(), want)
			}
			checkSharedAdmission(t, app, 0, 0, want, want)
		})
	}
}

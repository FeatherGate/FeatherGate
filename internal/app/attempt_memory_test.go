package app

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FeatherGate/FeatherGate/internal/admission"
)

// Observe the real adapter and both HTTP connections while the provider
// waits for permission to send headers, text and the final usage.
func TestAttemptMemoryChatStream(t *testing.T) {
	for _, retry := range []bool{false, true} {
		t.Run(map[bool]string{false: "primary", true: "retry"}[retry], func(t *testing.T) {
			const size = 512 << 10
			body, prompt := chatPayload(size)
			signature := strings.Repeat("s", 192<<10)
			header := strings.Replace(idleRoleChunk, `"assistant"`, `"assistant","thought_signature":"`+signature+`"`, 1)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			route := make(chan string)
			sendHeader, sendText, sendBackup, finish := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
			wait := func(ch <-chan struct{}) bool {
				select {
				case <-ch:
					return true
				case <-ctx.Done():
					return false
				}
			}
			var calls atomic.Int32
			app, key, _ := loopbackApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				raw, err := io.ReadAll(r.Body)
				if err != nil || !bytes.Contains(raw, []byte(prompt)) || !bytes.Contains(raw, []byte(`"model":"upstream-model"`)) {
					t.Error("incomplete request or wrong model")
					w.WriteHeader(400)
					return
				}
				select {
				case route <- r.URL.Path:
				case <-ctx.Done():
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if strings.HasPrefix(r.URL.Path, "/one/") {
					if !wait(sendHeader) {
						return
					}
					idleFixtureFrame(w, header)
					if !wait(sendText) {
						return
					}
					if retry {
						// An incomplete preamble must be discarded before trying route two.
						idleFixtureFrame(w, "[DONE]")
						return
					}
				} else if !wait(sendBackup) {
					return
				}
				idleFixtureFrame(w, idleTextChunk)
				if wait(finish) {
					io.WriteString(w, diagnosticSSE(idleFinishChunk, openAIContractUsage, "[DONE]"))
				}
			}))
			m := useMemoryLimit(t, app, 128)
			server := loopbackServer(t, app.Handler())
			if _, err := app.store.DB().ExecContext(ctx, `UPDATE routes SET cost_type='paid',input_price_nano=1000000,output_price_nano=5000000`); err != nil {
				t.Fatal(err)
			}
			response := make(chan *http.Response, 1)
			go func() {
				resp, err := postLoopbackChat(ctx, server, key.DisplayPrefix, body)
				if err != nil && ctx.Err() == nil {
					t.Error(err)
				}
				response <- resp
			}()
			awaitRoute := func(path string) admission.Snapshot {
				t.Helper()
				select {
				case got := <-route:
					if got != path+loopbackEndpoint {
						t.Fatalf("unexpected route %s", got)
					}
				case <-ctx.Done():
					t.Fatal("upstream not reached")
				}
				return m.Snapshot()
			}
			first := awaitRoute("/one")
			// The typed prompt and encoded request coexist. A second encoding
			// is still possible, but no response bytes have arrived.
			if first.Executing != 1 || first.ResponseBytes != 0 || first.HeldBytes < 2*size || first.ReservedBytes < 2*size {
				t.Fatalf("first request awaiting headers: %+v", first)
			}
			close(sendHeader)
			waitMemory(t, func() bool { return m.Snapshot().ResponseBytes >= int64(len(signature)) })
			buffered := m.Snapshot()
			if buffered.HeldBytes != first.HeldBytes+buffered.ResponseBytes {
				t.Fatalf("preamble displaced encoded body: first=%+v buffered=%+v", first, buffered)
			}
			close(sendText)
			if retry {
				second := awaitRoute("/two")
				if second.ResponseBytes != 0 || second.HeldBytes != first.HeldBytes || second.ReservedBytes == 0 || second.ReservedBytes+size >= first.ReservedBytes {
					t.Fatalf("previous attempt retained at final route: first=%+v second=%+v", first, second)
				}
				close(sendBackup)
			}
			resp := <-response
			if resp == nil || resp.StatusCode != 200 {
				t.Fatal("no successful stream")
			}
			defer resp.Body.Close()
			reader := bufio.NewReader(resp.Body)
			// Wait for actual downstream text, including any earlier metadata.
			var wire strings.Builder
			for {
				line, err := reader.ReadString('\n')
				if err != nil {
					t.Fatal(err)
				}
				wire.WriteString(line)
				if strings.Contains(line, `"content":"x"`) {
					break
				}
			}
			// The short text following the large role preamble can fall in
			// the same sampling bucket as zero. No preamble remains live.
			waitMemory(t, func() bool { return m.Snapshot().ResponseBytes == 0 })
			selected := m.Snapshot()
			if selected.Executing != 1 || selected.HeldBytes != first.HeldBytes || selected.ReservedBytes == 0 || selected.ReservedBytes+size >= first.ReservedBytes {
				t.Fatalf("incorrect body or build allowance after delivery: first=%+v selected=%+v", first, selected)
			}
			close(finish)
			if _, err := io.Copy(&wire, reader); err != nil {
				t.Fatal(err)
			}
			want := []string{idleTextChunk, idleFinishChunk, openAIContractUsage}
			if !retry {
				want = append([]string{header}, want...)
			}
			checkOpenAIWire(t, strings.ReplaceAll(wire.String(), `"model":"general-chat"`, `"model":"client"`), want)
			waitMemory(t, func() bool { return m.Snapshot().Active == 0 })
			attempts := 1 + boolInt(retry)
			if s := m.Snapshot(); s.ResponseBytes != 0 || s.Admitted != 1 || int(calls.Load()) != attempts {
				t.Fatalf("attempt count=%d final memory=%+v", calls.Load(), s)
			}
			checkSharedAdmission(t, app, 0, 0, 1, 1)
			var logged int
			err := app.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM request_logs l JOIN request_telemetry t ON l.id=t.request_id
				WHERE l.http_status=200 AND t.stream_outcome='complete' AND json_array_length(attempts_json)=? AND fallback_count=?
				AND actual_route_alias=? AND input_tokens=17 AND output_tokens=3 AND usage_quality='real' AND cost_nano=32`,
				attempts, attempts-1, []string{"route-1", "route-2"}[attempts-1]).Scan(&logged)
			if err != nil || logged != 1 {
				t.Fatalf("completed and billed logs=%d err=%v", logged, err)
			}
		})
	}
}

func TestOpenAIStreamToolFrameMemory(t *testing.T) {
	// A large tool event still needs transient decoding/encoding space,
	// even though the stream doesn't reserve a full argument buffer.
	const size = 1 << 20
	arguments := `{\"path\":\"` + strings.Repeat("x", size) + `\"}`
	frame := strings.Replace(diagnosticFinish, `"arguments":"{}"`, `"arguments":"`+arguments+`"`, 1)
	app, key, _ := loopbackApp(t, http.NotFoundHandler())
	m := useMemoryLimit(t, app, 64)
	calls := 0
	nativeHandlerTransport(app, func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		calls++
		if before := m.Snapshot().ReservedBytes; before < 512<<10 || before >= size {
			t.Errorf("unexpected reservation before tool output: %d", before)
		}
		return nativeResponsesTestResponse(diagnosticSSE(frame, "[DONE]"), true), nil
	})
	w := request(app.Handler(), http.MethodPost, loopbackEndpoint, app.cfg.APIHost, key.DisplayPrefix, []byte(admissionToolChatBody))
	if w.Code != 200 || calls != 1 || !bytes.Contains(w.Body.Bytes(), []byte(arguments)) ||
		!bytes.HasSuffix(w.Body.Bytes(), []byte("data: [DONE]\n\n")) {
		t.Fatalf("incomplete tool stream: status=%d calls=%d bytes=%d", w.Code, calls, w.Body.Len())
	}
	if s := m.Snapshot(); s.PeakBytes < 3*size || s.ResponseBytes != 0 {
		t.Fatalf("large tool frame unaccounted or retained: %+v", s)
	}
	checkSharedAdmission(t, app, 0, 0, 1, 1)
}

func TestAttemptMemoryNativeBody(t *testing.T) {
	app, route, token := nativeAdmissionServer(t)
	const size = 256 << 10
	text := strings.Repeat("x", size)
	nativeHandlerTransport(app, func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		raw, err := io.ReadAll(r.Body)
		if err != nil || string(raw) != `{"input":"`+text+`","model":"`+route.UpstreamModel+`"}` {
			t.Error("native body changed")
		}
		// A native request has no second encoder, even before headers.
		s := app.memory.Snapshot()
		if s.Executing != 1 || s.HeldBytes < 2*size || s.ResponseBytes != 0 || s.ReservedBytes != admission.ResponsePlan().Growth {
			t.Errorf("native request accounting: %+v", s)
		}
		return nativeHandlerJSON(r, 200, nativeAdmissionResponse), nil
	})
	body := []byte(`{"model":"` + route.Alias + `","input":"` + text + `"}`)
	w := request(app.Handler(), http.MethodPost, "/v1/responses", app.cfg.APIHost, token, body)
	if w.Code != 200 || w.Body.String() != nativeAdmissionResponse {
		t.Fatalf("unexpected native response: HTTP %d", w.Code)
	}
	nativeAdmissionIdle(t, app)
	checkSharedAdmission(t, app, 0, 0, 1, 1)
}

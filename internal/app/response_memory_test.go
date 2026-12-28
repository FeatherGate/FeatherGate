package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FeatherGate/FeatherGate/internal/admission"
)

// Keep both peers on real HTTP connections. Pause before EOF to distinguish
// admission while reading from an observation made only after the full reply.
func TestMemoryInFlightResponse(t *testing.T) {
	for _, tc := range []struct {
		name            string
		chunked, cancel bool
	}{
		{"length", false, false},
		{"chunked", true, false},
		{"cancel", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const prefix = `{"choices":[{"index":0,"message":{"role":"assistant","content":"`
			const suffix = `-end"},"finish_reason":"stop"}],"model":"upstream-model","usage":{"prompt_tokens":12,"completion_tokens":1}}`
			size, first := 18<<20, 64<<10
			if tc.chunked {
				size, first = 6<<20, 5<<20
			}
			padding := size - len(prefix) - len(suffix)
			block := strings.Repeat("x", 64<<10)
			writeText := func(w io.Writer, n int) error {
				for n > 0 {
					size := min(n, len(block))
					if _, err := io.WriteString(w, block[:size]); err != nil {
						return err
					}
					n -= size
				}
				return nil
			}
			var calls atomic.Int32
			paused, resume, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(resume) })
			defer release()
			app, key, _ := loopbackApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) != 1 {
					t.Error("retry during response pressure")
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				defer close(stopped)
				raw, err := io.ReadAll(r.Body)
				if err != nil || r.URL.Path != "/one/v1/chat/completions" || !bytes.Contains(raw, []byte(`"model":"upstream-model"`)) {
					t.Error("wrong primary route or model")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if !tc.chunked {
					w.Header().Set("Content-Length", strconv.Itoa(size))
				}
				io.WriteString(w, prefix)
				if err := writeText(w, first); err != nil {
					return
				}
				w.(http.Flusher).Flush()
				close(paused)
				select {
				case <-r.Context().Done():
					return
				case <-resume:
				}
				if err := writeText(w, padding-first); err != nil {
					return
				}
				io.WriteString(w, suffix)
			}))
			m := useMemoryLimit(t, app, 64)
			// 18 MiB at the declared-length multiplier crosses 64 MiB on
			// its own. For chunked replies, hold 46 MiB of synthetic credits
			// so that five received MiB suffice without a large allocation.
			if tc.chunked {
				holdSharedExecution(t, app, 23*admission.MiB)
				holdSharedExecution(t, app, 23*admission.MiB)
			}
			idle := m.Snapshot()
			server := loopbackServer(t, app.Handler())
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			client := make(chan error, 1)
			go func() {
				const request = `{"model":"general-chat","messages":[{"role":"user","content":"hello"}]}`
				resp, err := postLoopbackChat(ctx, server, key.DisplayPrefix, request)
				if err != nil {
					client <- err
					return
				}
				defer resp.Body.Close()
				// Check every output byte, including the public model alias
				// and the final usage object, with no second large client copy.
				got, want := sha256.New(), sha256.New()
				io.WriteString(want, prefix)
				writeText(want, padding)
				io.WriteString(want, strings.Replace(suffix, "upstream-model", "general-chat", 1))
				n, err := io.Copy(got, resp.Body)
				if err == nil && (resp.StatusCode != 200 || !bytes.Equal(got.Sum(nil), want.Sum(nil))) {
					err = fmt.Errorf("HTTP %d, unexpected output (%d bytes)", resp.StatusCode, n)
				}
				client <- err
			}()
			select {
			case <-paused:
			case err := <-client:
				t.Fatalf("client finished before upstream pause: %v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("upstream did not pause")
			}
			waitMemory(t, func() bool {
				s := m.Snapshot()
				if s.CommittedBytes <= s.LimitBytes || s.State != "critical" {
					return false
				}
				if tc.chunked {
					return s.ResponseBytes >= int64(first)
				}
				return s.ReservedBytes >= int64(size)
			})
			// No room remains even for a queue entry. The newcomer alone
			// must be rejected. It must not cause the active call to retry.
			refused, err := postLoopbackChat(t.Context(), server, key.DisplayPrefix, keepAliveChatBody)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := io.ReadAll(refused.Body)
			refused.Body.Close()
			if err != nil || refused.StatusCode != 503 || refused.Header.Get("Retry-After") != "1" || memoryResponseCode(raw) != "request_capacity_unavailable" {
				t.Fatalf("unexpected new request result: HTTP %d err=%v", refused.StatusCode, err)
			}
			if tc.cancel {
				cancel()
			} else {
				release()
			}
			err = <-client
			if tc.cancel && !errors.Is(err, context.Canceled) || !tc.cancel && err != nil {
				t.Fatalf("unexpected client result: %v", err)
			}
			select {
			case <-stopped:
			case <-time.After(4 * time.Second):
				t.Fatal("upstream did not stop")
			}
			waitMemory(t, func() bool { return m.Snapshot().Active == idle.Active })
			s := m.Snapshot()
			minimum := size
			if tc.cancel {
				minimum = first
			}
			if calls.Load() != 1 || s.ResponseBytes != 0 || s.PeakResponseBytes < int64(minimum) || s.CommittedBytes != idle.CommittedBytes || s.Waiting != 0 || s.Rejected != 1 {
				t.Fatalf("calls=%d memory after release=%+v", calls.Load(), s)
			}
			checkSharedAdmission(t, app, idle.Active, idle.CommittedBytes, 1, boolInt(!tc.cancel))
			var status, attempts, fallbacks, usage int
			var final string
			err = app.store.DB().QueryRowContext(t.Context(), `SELECT http_status,json_array_length(attempts_json),fallback_count,
				coalesce(final_error,''),coalesce(usage_quality='real' AND input_tokens=12 AND output_tokens=1,0)
				FROM request_logs`).Scan(&status, &attempts, &fallbacks, &final, &usage)
			if err != nil || attempts != 1 || fallbacks != 0 || tc.cancel && final != "downstream_closed" || !tc.cancel && (status != 200 || usage != 1) {
				t.Fatalf("logged status=%d attempts=%d fallbacks=%d usage=%d final=%q err=%v", status, attempts, fallbacks, usage, final, err)
			}
		})
	}
}

func TestMemoryRetryDoesNotKeepFirstAttempt(t *testing.T) {
	for _, stream := range []bool{true, false} {
		t.Run(strconv.FormatBool(stream), func(t *testing.T) {
			app, key, _ := loopbackApp(t, http.NotFoundHandler())
			m := useMemoryLimit(t, app, 128)
			count := 0
			nativeHandlerTransport(app, func(r *http.Request) (*http.Response, error) {
				count++
				if count == 1 {
					if stream {
						header := `{"choices":[{"index":0,"delta":{"role":"assistant","signature":"` + strings.Repeat("s", 512<<10) + `"}}]}`
						return nativeResponsesTestResponse(diagnosticSSE(header, "{"), true), nil
					}
					return nativeHandlerJSON(r, 200, strings.Repeat(" ", 512<<10)+"{"), nil
				}
				s := m.Snapshot()
				if count != 2 || s.ResponseBytes != 0 || s.PeakResponseBytes < 512<<10 || s.Executing != 1 {
					t.Errorf("prior response retained during retry: %+v attempts=%d", s, count)
				}
				if stream {
					return nativeResponsesTestResponse(diagnosticSSE(idleTextChunk, idleFinishChunk, "[DONE]"), true), nil
				}
				return nativeHandlerJSON(r, 200, `{"choices":[{"message":{"role":"assistant","content":"complete"},"finish_reason":"stop"}]}`), nil
			})
			body := strings.Replace(keepAliveChatBody, "true", strconv.FormatBool(stream), 1)
			w := request(app.Handler(), "POST", loopbackEndpoint, app.cfg.APIHost, key.DisplayPrefix, []byte(body))
			if w.Code != 200 || count != 2 {
				t.Fatalf("status=%d attempts=%d", w.Code, count)
			}
			checkSharedAdmission(t, app, 0, 0, 1, 1)
		})
	}
}

func TestMemoryGeminiCompletionReleasesReplayOnly(t *testing.T) {
	d := geminiTestStream(
		`{"candidates":[{"index":0,"content":{"parts":[{"text":"one"}]}},{"index":1,"content":{"parts":[{"text":"two"}]}}]}`,
		`{"candidates":[{"index":0,"finishReason":"STOP"}]}`,
		`{"candidates":[{"index":1,"finishReason":"STOP"}]}`,
	).(*geminiStreamDecoder)
	geminiReadChunk(t, d)
	all := d.partBytes
	if all == 0 || d.retained == 0 {
		t.Fatal("missing replay bytes")
	}
	for _, id := range []int{0, 1} {
		retained := d.retained - d.candidates[id].retained
		geminiReadChunk(t, d)
		if d.partBytes != all || d.retained != retained {
			t.Fatal("protocol total and retained bytes diverged")
		}
	}
	if d.retained != 0 {
		t.Fatal("finished candidates kept replay parts")
	}
}
func TestMemoryNestedPlaygroundResult(t *testing.T) {
	r := map[string]any{"response": map[string]any{"content": []any{strings.Repeat("<&>", 300)}}, "upstream_requests": []UpstreamRequestDebug{{Body: map[string]any{"data": strings.Repeat("x", 5000)}}}}
	held, growth := playgroundResultMemory(r)
	if held < 5900 || growth < 2*(5000+6*900) {
		t.Fatalf("underestimated nested values %d/%d", held, growth)
	}
}

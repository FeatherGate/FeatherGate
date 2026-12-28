package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestMultimodalFallbackBlockedByProviderErrorAndHTTPFailure(t *testing.T) {
	for _, failure := range []string{"provider_event", "provider_event_after_transport", "http_after_transport"} {
		t.Run(failure, func(t *testing.T) {
			req := nativeMultimodalRequest(t, "mixed")
			var calls, nonstream atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var input struct {
					Stream bool `json:"stream"`
				}
				_ = json.NewDecoder(r.Body).Decode(&input)
				if !input.Stream {
					nonstream.Add(1)
				}
				call := calls.Add(1)
				if failure != "provider_event" && call == 1 {
					w.Header().Set("Content-Type", "text/event-stream")
					return
				}
				if failure == "http_after_transport" {
					http.Error(w, "rejected", http.StatusUnauthorized)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"error\":{\"code\":\"invalid_request\",\"message\":\"fixture provider error\"}}\n\n")
			}))
			t.Cleanup(up.Close)
			routes := []Route{nativeMultimodalRoute(up.URL)}
			if failure != "provider_event" {
				routes = append(routes, nativeMultimodalRoute(up.URL))
			}
			g := testServer(t, testStore(t)).gateway
			w := httptest.NewRecorder()
			route, _, _, ttft, attempts, err := g.ExecuteStream(context.Background(), w, req, routes)
			if err == nil || route != nil || ttft != nil || nonstream.Load() != 0 || int(calls.Load()) != len(routes) || len(attempts) != len(routes) || w.Body.Len() != 0 {
				t.Fatalf("calls=%d nonstream=%d attempts=%+v err=%v body=%s", calls.Load(), nonstream.Load(), attempts, err, w.Body.String())
			}
			if failure != "http_after_transport" && attempts[len(attempts)-1].Diagnostics.ErrorCode != "upstream_provider_error" {
				t.Fatalf("provider cause lost: %+v", attempts)
			}
		})
	}
}

func TestCanceledMultimodalNativeStreamNeverRetries(t *testing.T) {
	req := nativeMultimodalRequest(t, "mixed")
	ready := make(chan struct{}, 1)
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		ready <- struct{}{}
		<-r.Context().Done()
	}))
	t.Cleanup(up.Close)
	g := testServer(t, testStore(t)).gateway
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	finished := make(chan struct{})
	var attempts []AttemptLog
	var err error
	w := httptest.NewRecorder()
	go func() {
		_, _, _, _, attempts, err = g.ExecuteStream(ctx, w, req, []Route{nativeMultimodalRoute(up.URL), nativeMultimodalRoute(up.URL)})
		close(finished)
	}()
	select {
	case <-ready:
	case <-time.After(3 * time.Second):
		t.Fatal("fixture not ready")
	}
	cancel()
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("cancellation did not finish")
	}
	if !errors.Is(err, context.Canceled) || calls.Load() != 1 || len(attempts) != 1 || attempts[0].Diagnostics.ErrorCode != "downstream_closed" || w.Body.Len() != 0 {
		t.Fatalf("calls=%d attempts=%+v err=%v body=%s", calls.Load(), attempts, err, w.Body.String())
	}
}

type syntheticFlushFailureWriter struct {
	*httptest.ResponseRecorder
	flushes int
}

func (w *syntheticFlushFailureWriter) FlushError() error {
	w.flushes++
	if w.flushes == 4 {
		return io.ErrClosedPipe
	}
	return nil
}

func TestMultichoiceFallbackEvidenceAndDONEFlushFailure(t *testing.T) {
	for _, failDone := range []bool{false, true} {
		t.Run(stringJSON(failDone), func(t *testing.T) {
			req := nativeMultimodalRequest(t, "mixed")
			putJSON(req.Raw, "n", 2)
			var calls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var input struct {
					Stream bool `json:"stream"`
				}
				_ = json.NewDecoder(r.Body).Decode(&input)
				if input.Stream {
					w.Header().Set("Content-Type", "text/event-stream")
					return
				}
				_, _ = io.WriteString(w, `{"id":"multi-id","stream_id":"stream-multi","choices":[{"index":0,"message":{"role":"assistant","content":"one","reasoning_content":"reason one"},"finish_reason":"stop"},{"index":1,"message":{"role":"assistant","content":"two","tool_calls":[{"id":"tool-multi","type":"function","function":{"name":"read","arguments":"{}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":8}}`)
			}))
			t.Cleanup(up.Close)
			g := testServer(t, testStore(t)).gateway
			recorder := httptest.NewRecorder()
			var w http.ResponseWriter = recorder
			if failDone {
				w = &syntheticFlushFailureWriter{ResponseRecorder: recorder}
			}
			_, usage, _, _, attempts, err := g.ExecuteStream(context.Background(), w, req, []Route{nativeMultimodalRoute(up.URL)})
			if calls.Load() != 2 || len(attempts) != 2 || (err != nil) != failDone {
				t.Fatalf("calls=%d attempts=%+v err=%v", calls.Load(), attempts, err)
			}
			e := attempts[1].Diagnostics.Stream
			if e.DeliveryMode != "nonstream_synthesized" || e.ExpectedChoices != 2 || !e.AllChoicesFinished || e.TerminalReceived || e.CompletionForwarded == failDone || e.FinishReasons[0] != "stop" || e.FinishReasons[1] != "tool_calls" || !e.UsageReceived {
				t.Fatalf("wrong synthetic completion evidence: %+v", e)
			}
			for _, want := range []string{`"index":0`, `"index":1`, `"content":"one"`, `"content":"two"`, `"reasoning_content":"reason one"`, `"id":"tool-multi"`, `"stream_id":"stream-multi"`, `"completion_tokens":8`, "data: [DONE]"} {
				if !strings.Contains(recorder.Body.String(), want) {
					t.Errorf("multi-choice fallback missing %s: %s", want, recorder.Body.String())
				}
			}
			var record RequestRecord
			applyStreamingMetrics(&record, usage, attempts, err == nil)
			if record.TPS != nil || record.TPSQuality != "unknown" {
				t.Fatalf("synthetic TPS=%v quality=%s", record.TPS, record.TPSQuality)
			}
		})
	}
}

func nativeMultimodalRequest(t *testing.T, media string) ChatRequest {
	t.Helper()
	parts := []string{`{"type":"text","text":"describe this input"}`}
	if media == "image" || media == "mixed" {
		parts = append(parts, `{"type":"image_url","image_url":{"url":"data:image/png;base64,`+testPNGBase64+`","detail":"high"}}`)
	}
	if media == "audio" || media == "mixed" {
		parts = append(parts, `{"type":"input_audio","input_audio":{"data":"`+testWAVBase64+`","format":"wav"}}`)
	}
	return auditRequest(t, `{"model":"public-model","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":[`+strings.Join(parts, ",")+`]}]}`)
}

func nativeMultimodalRoute(baseURL string) Route {
	first, total := 1, 5
	return Route{ID: 1, Alias: "native-test", ProviderProtocol: ProtocolOpenAI, ProviderBaseURL: baseURL, UpstreamModel: "upstream-model", Enabled: true, Available: true, ProviderStatus: "ready", ProviderAPIKey: "synthetic-key", FirstTokenTimeoutSec: &first, TotalTimeoutSec: &total, Capabilities: Capabilities{InputImage: CapabilitySupported, InputAudio: CapabilitySupported, OutputText: CapabilitySupported, Streaming: CapabilitySupported}}
}

func assertNativeMultimodalWire(t *testing.T, r *http.Request, req ChatRequest) {
	t.Helper()
	var got map[string]json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
		t.Error(err)
		return
	}
	if string(got["stream"]) != "true" {
		t.Errorf("stream changed to %s", got["stream"])
	}
	var actual, expected any
	if json.Unmarshal(got["messages"], &actual) != nil || json.Unmarshal(req.Raw["messages"], &expected) != nil || !reflect.DeepEqual(actual, expected) {
		t.Error("multimodal messages changed")
	}
}

func TestMultimodalEarlyFailureRestoresNonStreamFallbackWithInputs(t *testing.T) {
	for _, media := range []string{"image", "audio", "mixed"} {
		for _, failure := range []string{"headers", "EOF", "timeout"} {
			t.Run(media+"/"+failure, func(t *testing.T) {
				req := nativeMultimodalRequest(t, media)
				original, _ := json.Marshal(req.Raw)
				var streamCalls, nonstreamCalls atomic.Int32
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var got map[string]json.RawMessage
					if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
						t.Error(err)
						return
					}
					var actual, expected any
					if json.Unmarshal(got["messages"], &actual) != nil || json.Unmarshal(req.Raw["messages"], &expected) != nil || !reflect.DeepEqual(actual, expected) {
						t.Error("image/audio inputs changed")
					}
					if string(got["stream"]) == "true" {
						streamCalls.Add(1)
						if failure == "headers" {
							conn, _, err := w.(http.Hijacker).Hijack()
							if err != nil {
								t.Error(err)
								return
							}
							_ = conn.Close()
							return
						}
						w.Header().Set("Content-Type", "text/event-stream")
						w.WriteHeader(http.StatusOK)
						w.(http.Flusher).Flush()
						if failure == "timeout" && streamCalls.Load() == 1 {
							<-r.Context().Done()
						}
						return
					}
					nonstreamCalls.Add(1)
					if string(got["stream"]) != "false" {
						t.Errorf("stream=%s", got["stream"])
					}
					if _, exists := got["stream_options"]; exists {
						t.Error("stream_options retained in nonstream request")
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"id":"fallback-id","stream_id":"opaque-stream","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"fallback result","reasoning_content":"reasoned","tool_calls":[{"id":"call-1","type":"function","function":{"name":"describe","arguments":"{}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":4,"total_tokens":14}}`)
				}))
				t.Cleanup(up.Close)
				g := testServer(t, testStore(t)).gateway
				w := httptest.NewRecorder()
				routes := []Route{nativeMultimodalRoute(up.URL)}
				if failure == "timeout" {
					g.timeoutUnit = time.Millisecond
					budget, limit := 80, 500
					routes[0].FirstTokenTimeoutSec, routes[0].TotalTimeoutSec = &budget, &limit
					second := routes[0]
					second.ID = 2
					routes = append(routes, second)
				}
				route, usage, text, ttft, attempts, err := g.ExecuteStream(context.Background(), w, req, routes)
				if err != nil || route == nil || text != "fallback result" || ttft == nil || streamCalls.Load() != int32(len(routes)) || nonstreamCalls.Load() != 1 || len(attempts) != len(routes)+1 {
					t.Fatalf("stream=%d nonstream=%d text=%q ttft=%v attempts=%+v err=%v", streamCalls.Load(), nonstreamCalls.Load(), text, ttft, attempts, err)
				}
				after, _ := json.Marshal(req.Raw)
				if string(original) != string(after) {
					t.Fatal("original request mutated")
				}
				if attempts[0].Status != "failed" || attempts[len(routes)].Status != "success" || attempts[len(routes)].Ordinal != len(routes)+1 || !strings.Contains(strings.Join(attempts[len(routes)].ParameterChanges, "\n"), multimodalStreamFallbackChange) {
					t.Fatalf("incorrect fallback attempts: %+v", attempts)
				}
				if failure == "timeout" && attempts[0].Diagnostics.ErrorCode != "upstream_failover_timeout" {
					t.Fatalf("incorrect first event diagnostic: %+v", attempts[0])
				}
				e := attempts[len(routes)].Diagnostics.Stream
				if e == nil || e.DeliveryMode != "nonstream_synthesized" || e.TerminalReceived || !e.CompletionForwarded || !e.AllChoicesFinished || !e.UsageReceived || e.TimingVersion != 0 || e.OutputEvents != 0 || e.OutputFirstMS != nil || e.OutputLastMS != nil {
					t.Fatalf("invented native evidence: %+v", e)
				}
				for _, want := range []string{`"stream_id":"opaque-stream"`, `"reasoning_content":"reasoned"`, `"index":0`, `"id":"call-1"`, `"choices":[]`, `"total_tokens":14`, "data: [DONE]"} {
					if !strings.Contains(w.Body.String(), want) {
						t.Errorf("missing %s in SSE: %s", want, w.Body.String())
					}
				}
				var record RequestRecord
				applyStreamingMetrics(&record, usage, attempts, true)
				if record.TPS != nil || record.TPSQuality != "unknown" || streamDeliveryMode(attempts) != "nonstream_synthesized" {
					t.Fatalf("fallback TPS=%v quality=%s", record.TPS, record.TPSQuality)
				}
			})
		}
	}
}
func TestNativeMultimodalRetryKeepsStreamAndMessages(t *testing.T) {
	req := nativeMultimodalRequest(t, "mixed")
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertNativeMultimodalWire(t, r, req)
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		if calls.Add(1) == 1 {
			return
		}
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"native retry\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(up.Close)
	first, second := nativeMultimodalRoute(up.URL), nativeMultimodalRoute(up.URL)
	second.ID, second.Alias = 2, "native-second"
	g := testServer(t, testStore(t)).gateway
	w := httptest.NewRecorder()
	route, _, text, ttft, attempts, err := g.ExecuteStream(context.Background(), w, req, []Route{first, second})
	if err != nil || route == nil || route.ID != 2 || text != "native retry" || ttft == nil || calls.Load() != 2 || len(attempts) != 2 || attempts[0].Status != "failed" || attempts[1].Status != "success" {
		t.Fatalf("calls=%d route=%v ttft=%v attempts=%+v err=%v", calls.Load(), route, ttft, attempts, err)
	}
}

func TestGeminiUsageOnlyStreamNeverSucceedsAndCanRetryNativeRoute(t *testing.T) {
	for _, retry := range []bool{false, true} {
		t.Run(stringJSON(retry), func(t *testing.T) {
			req := auditRequest(t, `{"model":"public-model","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hello"}]}`)
			var calls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("alt") != "sse" || !strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
					t.Errorf("request did not retain native streaming endpoint: %s", r.URL)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if calls.Add(1) == 1 {
					_, _ = io.WriteString(w, "data: {\"usageMetadata\":{\"promptTokenCount\":3,\"candidatesTokenCount\":2}}\n\n")
					return
				}
				_, _ = io.WriteString(w, "data: {\"candidates\":[{\"index\":0,\"content\":{\"parts\":[{\"text\":\"native Gemini retry\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":3,\"candidatesTokenCount\":2}}\n\n")
			}))
			t.Cleanup(up.Close)
			first := nativeMultimodalRoute(up.URL)
			first.ProviderProtocol, first.UpstreamModel = ProtocolGemini, "gemini-2.5-flash"
			routes := []Route{first}
			if retry {
				second := first
				second.ID, second.Alias = 2, "gemini-second"
				routes = append(routes, second)
			}
			g := testServer(t, testStore(t)).gateway
			w := httptest.NewRecorder()
			route, _, text, ttft, attempts, err := g.ExecuteStream(context.Background(), w, req, routes)
			if len(attempts) == 0 || attempts[0].Status != "failed" || attempts[0].Diagnostics.ErrorCode != "upstream_incomplete_response" {
				t.Fatalf("usage-only first attempt was accepted: attempts=%+v err=%v", attempts, err)
			}
			if !retry {
				if err == nil || route != nil || ttft != nil || calls.Load() != 1 || w.Body.Len() != 0 {
					t.Fatalf("usage-only response committed: calls=%d route=%v ttft=%v err=%v body=%s", calls.Load(), route, ttft, err, w.Body.String())
				}
				return
			}
			if err != nil || route == nil || route.ID != 2 || text != "native Gemini retry" || ttft == nil || calls.Load() != 2 || len(attempts) != 2 || attempts[1].Status != "success" || !strings.Contains(w.Body.String(), "data: [DONE]") {
				t.Fatalf("native retry was not possible: calls=%d route=%v ttft=%v text=%q attempts=%+v err=%v body=%s", calls.Load(), route, ttft, text, attempts, err, w.Body.String())
			}
		})
	}
}

func TestExplicitNonStreamMultimodalRequestStillWorks(t *testing.T) {
	req := nativeMultimodalRequest(t, "mixed")
	req.Stream = false
	putJSON(req.Raw, "stream", false)
	delete(req.Raw, "stream_options")
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var got map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
			return
		}
		if string(got["stream"]) != "false" {
			t.Errorf("explicit stream=false changed: %s", got["stream"])
		}
		var actual, expected any
		if json.Unmarshal(got["messages"], &actual) != nil || json.Unmarshal(req.Raw["messages"], &expected) != nil || !reflect.DeepEqual(actual, expected) {
			t.Error("explicit nonstream multimodal messages changed")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"explicit nonstream"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":2}}`)
	}))
	t.Cleanup(up.Close)
	g := testServer(t, testStore(t)).gateway
	result, attempts, err := g.ExecuteNonStream(context.Background(), req, []Route{nativeMultimodalRoute(up.URL)})
	if err != nil || result.text != "explicit nonstream" || calls.Load() != 1 || len(attempts) != 1 || attempts[0].Status != "success" {
		t.Fatalf("calls=%d text=%q attempts=%+v err=%v", calls.Load(), result.text, attempts, err)
	}
}

func TestInterruptedNativeMultimodalStreamDoesNotRestart(t *testing.T) {
	req := nativeMultimodalRequest(t, "mixed")
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		assertNativeMultimodalWire(t, r, req)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"}}]}\n\n")
	}))
	t.Cleanup(up.Close)
	g := testServer(t, testStore(t)).gateway
	w := httptest.NewRecorder()
	route, usage, text, ttft, attempts, err := g.ExecuteStream(context.Background(), w, req, []Route{nativeMultimodalRoute(up.URL), nativeMultimodalRoute(up.URL)})
	if err == nil || route == nil || text != "partial" || ttft == nil || calls.Load() != 1 || len(attempts) != 1 || !strings.Contains(w.Body.String(), `"stream_interrupted"`) || strings.Contains(w.Body.String(), "data: [DONE]") {
		t.Fatalf("calls=%d text=%q ttft=%v attempts=%+v err=%v body=%s", calls.Load(), text, ttft, attempts, err, w.Body.String())
	}
	var record RequestRecord
	applyStreamingMetrics(&record, usage, attempts, err == nil)
	if record.TPS != nil || record.TPSQuality != "unknown" {
		t.Fatalf("partial stream TPS=%v quality=%s", record.TPS, record.TPSQuality)
	}
}

type observedStreamWriter struct {
	*httptest.ResponseRecorder
	flushed chan string
	pending string
}

func (w *observedStreamWriter) Write(p []byte) (int, error) {
	w.pending = string(p)
	return w.ResponseRecorder.Write(p)
}

func (w *observedStreamWriter) Flush() {
	w.ResponseRecorder.Flush()
	w.flushed <- w.pending
}

func TestNativeMultimodalForwardsBeforeCompletionAndTimesMeaningfulOutput(t *testing.T) {
	req := nativeMultimodalRequest(t, "mixed")
	releaseContent, releaseFinish := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertNativeMultimodalWire(t, r, req)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"\"}}]}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-releaseContent:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"first\"}}]}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-releaseFinish:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"last\"}}]}\n\ndata: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":4}}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(up.Close)
	g := testServer(t, testStore(t)).gateway
	w := &observedStreamWriter{ResponseRecorder: httptest.NewRecorder(), flushed: make(chan string, 8)}
	finished := make(chan struct{})
	var attempts []AttemptLog
	var ttft *int64
	var err error
	go func() {
		_, _, _, ttft, attempts, err = g.ExecuteStream(ctx, w, req, []Route{nativeMultimodalRoute(up.URL)})
		close(finished)
	}()
	awaitFlush := func(want string) {
		t.Helper()
		select {
		case data := <-w.flushed:
			if !strings.Contains(data, want) {
				t.Fatalf("flushed %s, want %s", data, want)
			}
		case <-ctx.Done():
			t.Fatal("stream did not flush before completion")
		}
		select {
		case <-finished:
			t.Fatal("stream completed before fixture release")
		default:
		}
	}
	awaitFlush(`"role":"assistant"`)
	// The fixture gates make early delivery observable independently of timing.
	time.Sleep(30 * time.Millisecond)
	close(releaseContent)
	awaitFlush(`"content":"first"`)
	time.Sleep(120 * time.Millisecond)
	close(releaseFinish)
	select {
	case <-finished:
	case <-ctx.Done():
		t.Fatal("stream did not complete")
	}
	if err != nil || ttft == nil || len(attempts) != 1 {
		t.Fatalf("ttft=%v attempts=%+v err=%v", ttft, attempts, err)
	}
	e := attempts[0].Diagnostics.Stream
	if e.OutputEvents != 2 || e.FirstEventMS == nil || e.OutputFirstMS == nil || e.OutputLastMS == nil || *e.OutputFirstMS <= *e.FirstEventMS || *e.OutputLastMS-*e.OutputFirstMS < 100 || *ttft < 30 {
		t.Fatalf("protocol event or completion polluted timing: ttft=%v evidence=%+v", ttft, e)
	}
	if !strings.Contains(w.Body.String(), "data: [DONE]") {
		t.Fatal("native stream terminal missing")
	}
}

func TestSynthesizeChatCompletionSSEPreservesChoicesToolsAndOptionalUsage(t *testing.T) {
	payload := []byte(`{
		"id":"chatcmpl-fallback",
		"object":"chat.completion",
		"created":1770000000,
		"model":"public-model",
		"choices":[{
			"index":0,
			"message":{"role":"assistant","content":"vision fallback ok","tool_calls":[{"id":"call-1","type":"function","function":{"name":"describe","arguments":"{}"}}]},
			"finish_reason":"tool_calls"
		}],
		"usage":{"prompt_tokens":8,"completion_tokens":3,"total_tokens":11}
	}`)

	events, err := synthesizeChatCompletionSSE(payload, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("events=%d, want content and finish events only", len(events))
	}
	var content struct {
		Object  string `json:"object"`
		Choices []struct {
			Delta struct {
				Role      string `json:"role"`
				Content   string `json:"content"`
				ToolCalls []struct {
					Index    int    `json:"index"`
					ID       string `json:"id"`
					Function struct {
						Name string `json:"name"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"delta"`
			FinishReason *string `json:"finish_reason"`
		} `json:"choices"`
		Usage json.RawMessage `json:"usage"`
	}
	if err = json.Unmarshal(events[0], &content); err != nil {
		t.Fatal(err)
	}
	if content.Object != "chat.completion.chunk" || len(content.Choices) != 1 || content.Choices[0].Delta.Role != "assistant" || content.Choices[0].Delta.Content != "vision fallback ok" || content.Choices[0].FinishReason != nil {
		t.Fatalf("unexpected synthesized content event: %#v", content)
	}
	if len(content.Choices[0].Delta.ToolCalls) != 1 || content.Choices[0].Delta.ToolCalls[0].Index != 0 || content.Choices[0].Delta.ToolCalls[0].ID != "call-1" || content.Choices[0].Delta.ToolCalls[0].Function.Name != "describe" {
		t.Fatalf("tool call was not preserved with an SSE index: %#v", content.Choices[0].Delta.ToolCalls)
	}
	if len(content.Usage) != 0 {
		t.Fatalf("usage leaked without stream_options.include_usage: %s", content.Usage)
	}
	var finish struct {
		Choices []struct {
			Delta        map[string]any `json:"delta"`
			FinishReason string         `json:"finish_reason"`
		} `json:"choices"`
	}
	if err = json.Unmarshal(events[1], &finish); err != nil {
		t.Fatal(err)
	}
	if len(finish.Choices) != 1 || len(finish.Choices[0].Delta) != 0 || finish.Choices[0].FinishReason != "tool_calls" {
		t.Fatalf("unexpected synthesized finish event: %#v", finish)
	}

	events, err = synthesizeChatCompletionSSE(payload, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 {
		t.Fatalf("events=%d, want content, finish, and usage events", len(events))
	}
	var usageEvent struct {
		Choices []any `json:"choices"`
		Usage   struct {
			TotalTokens int `json:"total_tokens"`
		} `json:"usage"`
	}
	if err = json.Unmarshal(events[2], &usageEvent); err != nil {
		t.Fatal(err)
	}
	if len(usageEvent.Choices) != 0 || usageEvent.Usage.TotalTokens != 11 {
		t.Fatalf("unexpected synthesized usage event: %#v", usageEvent)
	}
}

func TestMultimodalStreamFallbackRetriesNonStreamAndLogsSynthesizedSSE(t *testing.T) {
	var streamCalls, nonStreamCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Stream bool `json:"stream"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		if input.Stream {
			streamCalls.Add(1)
			hijacker, ok := w.(http.Hijacker)
			if !ok {
				http.Error(w, "hijacking unavailable", http.StatusInternalServerError)
				return
			}
			connection, _, err := hijacker.Hijack()
			if err == nil {
				_ = connection.Close()
			}
			return
		}
		nonStreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"atg-fallback","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"ATG-FALLBACK-VISION-OK"},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":3,"total_tokens":10}}`)
	}))
	t.Cleanup(upstream.Close)

	store := testStore(t)
	server := testServer(t, store)
	requestJSON := json.RawMessage(`{"model":"vision-test","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":[{"type":"text","text":"describe"},{"type":"image_url","image_url":{"url":"data:image/png;base64,` + testPNGBase64 + `"}}]}]}`)
	body, err := json.Marshal(playgroundInput{
		TargetType: "temporary",
		BaseURL:    upstream.URL + "/v1",
		APIKey:     "temporary-key",
		Protocol:   ProtocolOpenAI,
		Request:    requestJSON,
	})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/admin/api/tools/playground", strings.NewReader(string(body)))
	response := httptest.NewRecorder()
	server.adminPlayground(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("admin envelope status=%d body=%s", response.Code, response.Body.String())
	}
	var result struct {
		RequestID    string       `json:"request_id"`
		Success      bool         `json:"success"`
		HTTPStatus   int          `json:"http_status"`
		RawSSE       string       `json:"raw_sse"`
		Text         string       `json:"text"`
		Attempts     []AttemptLog `json:"attempts"`
		DeliveryMode string       `json:"delivery_mode"`
		TPS          *float64     `json:"tps"`
		TPSQuality   string       `json:"tps_quality"`
		TPSBasis     string       `json:"tps_basis"`
	}
	if err = json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if !result.Success || result.HTTPStatus != http.StatusOK || result.Text != "ATG-FALLBACK-VISION-OK" || result.RequestID == "" {
		t.Fatalf("unexpected Playground fallback response: %#v body=%s", result, response.Body.String())
	}
	if result.DeliveryMode != "nonstream_synthesized" || result.TPS != nil || result.TPSQuality != "unknown" || result.TPSBasis != "unknown" {
		t.Fatalf("Playground mislabeled synthesized delivery: %+v", result)
	}
	if streamCalls.Load() != 1 || nonStreamCalls.Load() != 1 {
		t.Fatalf("upstream calls stream=%d nonstream=%d, want one of each", streamCalls.Load(), nonStreamCalls.Load())
	}
	if !strings.Contains(result.RawSSE, "ATG-FALLBACK-VISION-OK") || !strings.Contains(result.RawSSE, `"choices":[]`) || !strings.Contains(result.RawSSE, `"total_tokens":10`) || !strings.Contains(result.RawSSE, "data: [DONE]") {
		t.Fatalf("synthesized SSE is incomplete: %s", result.RawSSE)
	}
	if len(result.Attempts) != 2 || result.Attempts[0].Ordinal != 1 || result.Attempts[0].Status != "failed" || result.Attempts[1].Ordinal != 2 || result.Attempts[1].Status != "success" || !strings.Contains(strings.Join(result.Attempts[1].ParameterChanges, "\n"), multimodalStreamFallbackChange) {
		t.Fatalf("fallback attempts were not recorded accurately: %#v", result.Attempts)
	}

	var source, routeAlias, attemptsJSON string
	var success, status, fallbackCount int
	if err = store.DB().QueryRow(`SELECT source,success,http_status,fallback_count,actual_route_alias,attempts_json FROM request_logs WHERE id=?`, result.RequestID).Scan(&source, &success, &status, &fallbackCount, &routeAlias, &attemptsJSON); err != nil {
		t.Fatal(err)
	}
	if source != "playground" || success != 1 || status != http.StatusOK || fallbackCount != 1 || routeAlias != "vision-test" || !strings.Contains(attemptsJSON, multimodalStreamFallbackChange) {
		t.Fatalf("fallback log source=%q success=%d status=%d count=%d route=%q attempts=%s", source, success, status, fallbackCount, routeAlias, attemptsJSON)
	}
}

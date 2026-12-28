package app

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

const anthropicUsageDelta = `{"type":"message_delta","delta":{},"usage":{"input_tokens":17,"output_tokens":3}}`

func TestAnthropicUsageDeltaCannotSelectRoute(t *testing.T) {
	const (
		start = `{"type":"message_start","error":null,"message":{"id":"m"}}`
		text  = `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}`
		stop  = `{"type":"message_delta","error":null,"delta":{"stop_reason":"end_turn"}}`
	)
	in := auditRequest(t, `{"model":"m","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hello"}]}`)
	decoder := NewAnthropicAdapter().NewStreamDecoder(Route{}, in, strings.NewReader(diagnosticSSE(anthropicUsageDelta, anthropicDone)))
	_, _, u, valid, done, err := decoder.Next()
	if err != nil || done || valid || u == nil || value64(u.InputTokens) != 17 || value64(u.OutputTokens) != 3 {
		t.Fatalf("usage-only event: valid=%t done=%t usage=%+v err=%v", valid, done, u, err)
	}
	if _, _, _, valid, done, err = decoder.Next(); err != nil || valid || !done {
		t.Fatalf("usage-only terminal: valid=%t done=%t err=%v", valid, done, err)
	}
	store := testStore(t)
	for _, tc := range []struct {
		name             string
		events           []string
		wantText, finish string
	}{
		{"usage_only", []string{anthropicUsageDelta, anthropicDone}, "", ""},
		{"normal", []string{start, text, anthropicUsageDelta, stop, anthropicDone}, "ok", "stop"},
		{"empty", []string{start, anthropicUsageDelta, stop, anthropicDone}, "", "stop"},
		{"filtered", []string{start, anthropicUsageDelta, `{"type":"message_delta","delta":{"stop_reason":"refusal"}}`, anthropicDone}, "", "content_filter"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, diagnosticSSE(tc.events...))
			}))
			defer up.Close()
			route := nativeMultimodalRoute(up.URL)
			route.ProviderProtocol = ProtocolAnthropic
			g := testServer(t, store).gateway
			defer g.CloseUpstreams()
			w := httptest.NewRecorder()
			selected, usage, text, ttft, attempts, err := g.ExecuteStream(t.Context(), w, in, []Route{route})
			if len(attempts) != 1 || attempts[0].Diagnostics == nil || attempts[0].Diagnostics.Stream == nil {
				t.Fatalf("missing stream diagnostics: attempts=%+v err=%v", attempts, err)
			}
			diag := attempts[0].Diagnostics
			if !diag.Stream.UsageReceived || !diag.Stream.TerminalReceived {
				t.Fatalf("missing evidence: %+v", diag.Stream)
			}
			if tc.finish == "" {
				if err == nil || selected != nil || ttft != nil || w.Flushed || w.Body.Len() != 0 || diag.ErrorCode != "upstream_incomplete_response" || diag.Stream.CompletionForwarded {
					t.Fatalf("usage committed an empty stream: diag=%+v err=%v body=%s", diag, err, w.Body.String())
				}
				return
			}
			body := w.Body.String()
			if err != nil || selected == nil || text != tc.wantText || value64(usage.InputTokens) != 17 || value64(usage.OutputTokens) != 3 ||
				!strings.Contains(body, `"role":"assistant"`) || !strings.Contains(body, `"prompt_tokens":17`) || !strings.Contains(body, `"finish_reason":"`+tc.finish+`"`) || strings.Count(body, "[DONE]") != 1 {
				t.Fatalf("lost role, usage or finish: text=%q usage=%+v err=%v body=%s", text, usage, err, body)
			}
		})
	}
}

func TestNativeStreamErrorPriorityPreventsMultimodalReplay(t *testing.T) {
	const (
		envelope = `{"error":{"code":429,"message":"synthetic-key"}}`
		typeOnly = `{"type":"error","code":429,"message":"synthetic-key"}`
	)
	in := nativeMultimodalRequest(t, "image")
	store := testStore(t)
	for _, tc := range []struct {
		name    string
		adapter Adapter
		stream  string
	}{
		{"anthropic_error_object", NewAnthropicAdapter(), diagnosticSSE(envelope)},
		{"anthropic_conflicting_type", NewAnthropicAdapter(), "event: message_stop\n" + diagnosticSSE(typeOnly)},
		{"anthropic_conflicting_error", NewAnthropicAdapter(), "event: message_stop\n" + diagnosticSSE(envelope)},
		{"anthropic_bad_shape", NewAnthropicAdapter(), diagnosticSSE(`{"type":1,"error":{"code":429}}`)},
		{"gemini_type_only", NewGeminiAdapter(), diagnosticSSE(typeOnly)},
		{"gemini_bad_candidate", NewGeminiAdapter(), diagnosticSSE(`{"candidates":false,"error":{"code":429}}`)},
		{"gemini_conflicting_content", NewGeminiAdapter(), diagnosticSSE(`{"type":"error","code":429,"candidates":[{"finishReason":"STOP"}]}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, tc.stream)
			}))
			defer up.Close()
			route := nativeMultimodalRoute(up.URL)
			route.ProviderProtocol = tc.adapter.Protocol()
			decoder := tc.adapter.NewStreamDecoder(route, in, strings.NewReader(tc.stream))
			data, _, _, valid, done, err := decoder.Next()
			var provider *providerStreamError
			if !errors.As(err, &provider) || provider.code != "429" || provider.nonstream || strings.Contains(provider.message, route.ProviderAPIKey) ||
				valid || done || len(data) != 0 || decoderEvidence(t, decoder).TerminalReceived {
				t.Errorf("provider error misclassified: valid=%t done=%t err=%v", valid, done, err)
			}
			g := testServer(t, store).gateway
			defer g.CloseUpstreams()
			w := httptest.NewRecorder()
			selected, _, _, _, attempts, err := g.ExecuteStream(t.Context(), w, in, []Route{route})
			if err == nil || selected != nil || w.Flushed || w.Body.Len() != 0 || calls.Load() != 1 || len(attempts) != 1 ||
				attempts[0].Diagnostics == nil || attempts[0].Diagnostics.ErrorCode != "upstream_provider_error" || attempts[0].Diagnostics.ErrorStage != "first_event" {
				t.Fatalf("provider error committed or replayed: calls=%d attempts=%d err=%v body=%s", calls.Load(), len(attempts), err, w.Body.String())
			}
		})
	}
}

func TestGeminiNullErrorKeepsFilteredOutput(t *testing.T) {
	d := geminiTestStream(`{"error":null,"promptFeedback":{"blockReason":"SAFETY"}}`)
	data, _, _, valid, done, err := d.Next()
	if err != nil || done || !valid || !json.Valid(data) || !strings.Contains(string(data), `"finish_reason":"content_filter"`) {
		t.Fatalf("null error suppressed valid output: valid=%t done=%t data=%s err=%v", valid, done, data, err)
	}
}

func TestAnthropicNamedTerminalDoesNotHideInvalidType(t *testing.T) {
	stream := "event: message_stop\n" + diagnosticSSE(`{"type":1,"error":null}`)
	d := NewAnthropicAdapter().NewStreamDecoder(Route{}, ChatRequest{}, strings.NewReader(stream))
	_, _, _, valid, done, err := d.Next()
	var protocol *protocolDiagnosticError
	if !errors.As(err, &protocol) || valid || done || decoderEvidence(t, d).TerminalReceived {
		t.Fatalf("malformed terminal accepted: valid=%t done=%t err=%v", valid, done, err)
	}
}

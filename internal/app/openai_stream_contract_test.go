package app

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const openAIContractUsage = `{"choices":[],"usage":{"prompt_tokens":17,"completion_tokens":3}}`

func TestOpenAIResponseContractInvalidChoices(t *testing.T) {
	a := NewOpenAIAdapter()
	for _, choice := range []string{
		`null`, `{}`, `{"finish_reason":null}`, `{"index":-1}`, `{"index":"0"}`, `{"index":null}`,
		`{"index":0,"delta":null}`, `{"index":0,"message":null}`, `{"index":0,"message":{}}`,
		`{"index":0,"finish_reason":null,"thought_signature":"signed"}`,
		`{"index":0,"delta":{"annotations":[]},"vendor":{"signed":true}}`,
		`{"index":{"signature":"signed"},"delta":{"annotations":[]}}`,
		`{"index":0,"delta":{"reasoning_details":[],"thought_signature":"signed"}}`,
		`{"delta":{"annotations":[{}]}}`, `{"delta":{"reasoning_details":[null]}}`,
		`{"delta":{"metadata":{"value":null}}}`, `{"delta":{"annotations":[],"vendor":0}}`,
		`{"message":null}`, `{"delta":null}`, `{"message":{}}`, `{"message":{"tool_calls":[{}]}}`,
		`{"delta":{"content":[null]}}`, `{"message":{"content":[{}]}}`,
		`{"message":{"images":[{}]}}`, `{"delta":{"reasoning":false}}`,
		`{"message":{"content":"answer"}},null`,
	} {
		body := `{"choices":[` + choice + `],"usage":{"prompt_tokens":7,"completion_tokens":3}}`
		var pe *protocolDiagnosticError
		if data, _, _, err := a.DecodeChatResponse(Route{}, ChatRequest{}, []byte(body)); !errors.As(err, &pe) || pe.code != "upstream_invalid_response" || len(data) > 0 {
			t.Errorf("JSON accepted %s: err=%v", choice, err)
		}
	}
}

func TestOpenAIStreamContractChoiceCompatibility(t *testing.T) {
	a := NewOpenAIAdapter()
	for _, choice := range []string{
		`{"delta":{"role":"assistant"}}`, `{"finish_reason":"stop"}`, `{"finish_reason":"length"}`,
		`{"delta":{"refusal":"blocked"}}`, `{"delta":{},"finish_reason":"content_filter"}`,
		`{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{}"}}]}}`,
		`{"delta":{"function_call":{"name":"lookup"}}}`, `{"delta":{"reasoning_content":"progress"}}`,
		`{"delta":{"content":[{"type":"text","text":"hello"}]}}`,
		`{"delta":{"images":[{"image_url":{"url":"data:image/png;base64,AA=="}}]}}`,
		`{"delta":{"audio":{"data":"AA=="}}}`, `{"delta":{"reasoning":{"summary":"progress"}}}`,
	} {
		body := `{"choices":[` + choice + `],"error":null}`
		decoder := a.NewStreamDecoder(Route{}, ChatRequest{Stream: true}, strings.NewReader(diagnosticSSE(body, "[DONE]")))
		if data, _, _, valid, done, err := decoder.Next(); err != nil || !valid || done || len(data) == 0 {
			t.Errorf("stream rejected %s: valid=%v done=%v err=%v", choice, valid, done, err)
		}
		if data, _, _, err := a.DecodeChatResponse(Route{}, ChatRequest{}, []byte(strings.Replace(body, `"delta"`, `"message"`, 1))); err != nil || len(data) == 0 {
			t.Errorf("JSON rejected %s: err=%v", choice, err)
		}
	}
	// Empty text still needs either output or a recognized finish.
	for _, choice := range []string{`{"delta":{"content":""}}`, `{"delta":{"content":""},"finish_reason":null}`} {
		body := `{"choices":[` + choice + `]}`
		d := a.NewStreamDecoder(Route{}, ChatRequest{}, strings.NewReader(diagnosticSSE(body, "[DONE]")))
		if data, _, _, valid, done, err := d.Next(); err != nil || valid || done || len(data) != 0 {
			t.Errorf("empty event selected a route: %s", body)
		}
		if _, _, _, err := a.DecodeChatResponse(Route{}, ChatRequest{}, []byte(strings.Replace(body, `"delta"`, `"message"`, 1))); err != nil {
			t.Errorf("JSON behavior changed for %s: %v", body, err)
		}
	}
	for _, finish := range []string{`123`, `"nonstandard"`, `""`} {
		body := `{"choices":[{"index":0,"finish_reason":` + finish + `}]}`
		d := a.NewStreamDecoder(Route{}, ChatRequest{Stream: true}, strings.NewReader(diagnosticSSE(body, "[DONE]")))
		if data, _, _, valid, done, _ := d.Next(); valid || done || len(data) > 0 {
			t.Errorf("untrusted finish selected route: %s", body)
		}
		if _, _, _, err := a.DecodeChatResponse(Route{}, ChatRequest{}, []byte(body)); err == nil {
			t.Errorf("untrusted finish accepted as sole JSON choice: %s", body)
		}
	}
}

func TestOpenAIStreamContractTypeErrorNoReplay(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, diagnosticSSE(`{"type":"error","message":"denied"}`))
	}))
	defer up.Close()
	g := testServer(t, testStore(t)).gateway
	defer g.CloseUpstreams()
	w := httptest.NewRecorder()
	route := nativeMultimodalRoute(up.URL)
	_, _, _, _, attempts, err := g.ExecuteStream(t.Context(), w, nativeMultimodalRequest(t, "image"), []Route{route})
	if err == nil || calls.Load() != 1 || w.Body.Len() != 0 || len(attempts) != 1 || attempts[0].Diagnostics == nil || attempts[0].Diagnostics.ErrorCode != "upstream_provider_error" {
		t.Fatalf("explicit stream error triggered replay or wrong classification: calls=%d attempts=%+v err=%v", calls.Load(), attempts, err)
	}
}

func TestOpenAIStreamContractLeadingUsage(t *testing.T) {
	const (
		early   = `{"usage":{"prompt_tokens":11,"completion_tokens":1}}`
		content = `{"choices":[{"delta":{"content":"answer"}}]}`
	)
	for _, tc := range []struct {
		name, base string
		hidden     bool
	}{
		{"compatible", "https://example.invalid/v1", false},
		{"injected", "https://api.openai.com/v1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// In-memory decoder only. The official host selects automatic usage hiding.
			decoder := NewOpenAIAdapter().NewStreamDecoder(diagnosticRoute(tc.base), ChatRequest{Model: "public"}, strings.NewReader(diagnosticSSE(early, content, openAIContractUsage, "[DONE]")))
			data, _, u, valid, done, err := decoder.Next()
			if err != nil || done || valid || len(data) != 0 || u == nil || value64(u.InputTokens) != 11 {
				t.Fatalf("leading usage: data=%s usage=%+v valid=%v done=%v err=%v", data, u, valid, done, err)
			}
			data, text, u, valid, done, err := decoder.Next()
			if err != nil || done || !valid || text != "answer" || strings.Contains(string(data), `"usage"`) || u == nil || value64(u.InputTokens) != 11 {
				t.Fatalf("accounting on first choice: data=%s usage=%+v err=%v", data, u, err)
			}
			data, _, u, valid, done, err = decoder.Next()
			if err != nil || done || !valid || (len(data) == 0) != tc.hidden || u == nil || value64(u.InputTokens) != 17 {
				t.Fatalf("trailing usage: data=%s usage=%+v err=%v", data, u, err)
			}
			if data, _, _, valid, done, err = decoder.Next(); err != nil || !done || valid || len(data) != 0 {
				t.Fatalf("terminal: valid=%v done=%v err=%v", valid, done, err)
			}
			// Without an explicit client request, even a leading usage value
			// with no later replacement stays internal at the terminal.
			decoder = NewOpenAIAdapter().NewStreamDecoder(diagnosticRoute(tc.base), ChatRequest{Model: "public"}, strings.NewReader(diagnosticSSE(early, content, "[DONE]")))
			for i := range 3 {
				data, _, _, valid, done, err = decoder.Next()
				if err != nil || valid != (i == 1) || done != (i == 2) || strings.Contains(string(data), `"usage"`) {
					t.Fatalf("unrequested leading usage leaked at event %d: data=%s err=%v", i, data, err)
				}
			}
		})
	}
}

func TestOpenAIStreamContractExtensionsAfterOutput(t *testing.T) {
	stream := diagnosticSSE(
		`{"choices":[{"index":0,"delta":{"content":"answer"}}]}`,
		`{"choices":[{"index":0,"delta":{"thought_signature":"signature-one"}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"extra_content":{"google":{"thought_signature":"signature-two"}}}]}}]}`,
		`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`, "[DONE]")
	d := NewOpenAIAdapter().NewStreamDecoder(Route{}, ChatRequest{Stream: true}, strings.NewReader(stream))
	progress := 0
	d.(StreamProgressReporter).SetProgressCallback(func() { progress++ })
	for _, want := range []string{"answer", "signature-one", "signature-two", "stop"} {
		data, _, _, _, done, err := d.Next()
		if err != nil || done || !strings.Contains(string(data), want) || progress != 1 {
			t.Fatalf("lost %s or counted metadata as progress: data=%s progress=%d err=%v", want, data, progress, err)
		}
	}
	if _, _, _, _, done, err := d.Next(); err != nil || !done || progress != 1 {
		t.Fatalf("stream did not complete: progress=%d err=%v", progress, err)
	}
}

func TestOpenAIStreamContractNonstandardFinishAfterOutput(t *testing.T) {
	const (
		answer = `{"choices":[{"index":0,"delta":{"content":"answer"}}]}`
		eos    = `{"choices":[{"index":0,"delta":{},"finish_reason":"eos"}],"usage":{"prompt_tokens":23,"completion_tokens":4}}`
	)
	in := auditRequest(t, `{"model":"client","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hello"}]}`)
	for _, leading := range []bool{false, true} {
		stream := diagnosticSSE(answer, eos, "[DONE]")
		if leading {
			stream = diagnosticSSE(openAIContractUsage) + stream
		}
		d := NewOpenAIAdapter().NewStreamDecoder(Route{}, in, strings.NewReader(stream))
		if leading {
			if data, _, _, valid, done, err := d.Next(); err != nil || done || valid || len(data) > 0 {
				t.Fatalf("leading usage selected route: data=%s err=%v", data, err)
			}
		}
		if _, text, _, valid, done, err := d.Next(); err != nil || done || !valid || text != "answer" {
			t.Fatalf("answer missing (leading=%v): text=%q err=%v", leading, text, err)
		}
		data, _, u, _, done, err := d.Next()
		if err != nil || done || !strings.Contains(string(data), `"finish_reason":"eos"`) || !strings.Contains(string(data), `"prompt_tokens":23`) || u == nil || value64(u.InputTokens) != 23 || value64(u.OutputTokens) != 4 {
			t.Errorf("lost compatible finish or new counters (leading=%v): data=%s usage=%+v err=%v", leading, data, u, err)
		}
		data, _, _, _, done, err = d.Next()
		ev := decoderEvidence(t, d)
		if err != nil || !done || len(data) > 0 || !ev.UsageReceived || !ev.TerminalReceived || ev.AllChoicesFinished {
			t.Errorf("unexpected completion or duplicate usage (leading=%v): data=%s evidence=%+v err=%v", leading, data, ev, err)
		}
	}
}

// A stream can start with one or more empty deltas (or a filter envelope).
// The same placeholder cannot be the only answer to a non-stream request.
func TestOpenAIStreamContractPreambles(t *testing.T) {
	const answer = `{"choices":[{"index":0,"delta":{"content":"answer"},"finish_reason":"stop"}]}`
	a := NewOpenAIAdapter()
	for _, frame := range []string{
		`{"choices":[{"delta":{}}]}`,
		`{"choices":[{"index":0,"delta":{},"finish_reason":null}]}`,
		`{"choices":[{"index":0,"delta":{"content":null}}]}`,
		`{"choices":[{"index":0,"delta":{"content":null,"tool_calls":[]}}]}`,
		`{"choices":[{"index":0,"delta":{"content":null,"reasoning_content":""}}]}`,
		`{"choices":[{"index":0,"delta":{"content":null,"annotations":[]}}]}`,
		`{"choices":[{"index":0,"delta":{"content":null,"reasoning_details":[ ]}}]}`,
		`{"choices":[{"index":0,"delta":{"content":null,"function_call":{}}}]}`,
		`{"choices":[{"delta":{"audio":{}}}]}`,
		`{"choices":[{"delta":{"annotations":[ ],"metadata":{ },"tool_calls":[]}}]}`,
		`{"choices":[{"index":0,"finish_reason":null}]}`,
		`{"choices":[{"index":0}]}`,
		`{"choices":[{"index":1,"finish_reason":null,"logprobs":null}]}`,
		`{"choices":[{"index":0,"message":null,"delta":{}}]}`,
		`{"choices":[{"index":0,"delta":{},"content_filter_results":{"hate":{"filtered":false}}}]}`,
		`{"choices":[{"index":0,"delta":{},"logprobs":{"content":[]}}]}`,
		`{"choices":[]}`,
		`{"choices":[],"prompt_filter_results":[{"prompt_index":0}]}`,
		`{"choices":[],"usage":null,"prompt_filter_results":[]}`,
	} {
		d := a.NewStreamDecoder(Route{}, ChatRequest{Stream: true}, strings.NewReader(diagnosticSSE(frame, frame, answer, "[DONE]")))
		progress := 0
		d.(StreamProgressReporter).SetProgressCallback(func() { progress++ })
		for range 2 {
			data, text, usage, valid, done, err := d.Next()
			if err != nil || len(data) != 0 || valid || done || text != "" || usage != nil || progress != 0 {
				t.Errorf("preamble %s: valid=%v done=%v progress=%d err=%v", frame, valid, done, progress, err)
				break
			}
		}
		if _, text, _, valid, done, err := d.Next(); err != nil || !valid || done || text != "answer" || progress != 1 {
			t.Errorf("answer after %s: valid=%v done=%v text=%q progress=%d err=%v", frame, valid, done, text, progress, err)
		}
		if _, _, _, _, done, err := d.Next(); err != nil || !done || !decoderEvidence(t, d).AllChoicesFinished {
			t.Errorf("ignored placeholder changed completion evidence: %s", frame)
		}
		var pe *protocolDiagnosticError
		if out, _, _, err := a.DecodeChatResponse(Route{}, ChatRequest{}, []byte(frame)); !errors.As(err, &pe) || pe.code != "upstream_invalid_response" || len(out) != 0 {
			t.Errorf("non-stream response accepted placeholder %s", frame)
		}
	}
}

func TestOpenAIStreamContractMixedPreamble(t *testing.T) {
	const mixed = `{"choices":[{"delta":{}},{"index":1,"finish_reason":null},{"delta":{"annotations":[]}},{"index":0,"delta":{"content":"answer"},"finish_reason":"stop"}]}`
	a := NewOpenAIAdapter()
	d := a.NewStreamDecoder(Route{}, ChatRequest{Stream: true}, strings.NewReader(diagnosticSSE(mixed, "[DONE]")))
	data, text, _, valid, done, err := d.Next()
	if err != nil || done || !valid || text != "answer" || !strings.Contains(string(data), `"delta":{}`) || !decoderEvidence(t, d).AllChoicesFinished {
		t.Fatalf("lost a mixed frame or its completion: data=%s err=%v", data, err)
	}
	// A non-empty sibling does not exempt an invalid member from validation.
	bad := strings.Replace(mixed, `{"delta":{}}`, `null`, 1)
	d = a.NewStreamDecoder(Route{}, ChatRequest{Stream: true}, strings.NewReader(diagnosticSSE(bad, "[DONE]")))
	if _, _, _, valid, _, err := d.Next(); err == nil || valid {
		t.Fatal("accepted a null choice in a mixed frame")
	}
}

func TestOpenAIStreamContractPreambleTimeout(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if strings.HasPrefix(r.URL.Path, "/backup/") {
			idleFixtureFrame(w, idleTextChunk)
			idleFixtureFrame(w, "[DONE]")
			return
		}
		for {
			idleFixtureFrame(w, `{"choices":[{"index":0,"delta":{},"finish_reason":null}]}`)
			idleFixtureFrame(w, `{"choices":[],"prompt_filter_results":[]}`)
			idleFixtureFrame(w, `{"choices":[{"index":0,"delta":{"reasoning_details":[]}}]}`)
			idleFixtureFrame(w, `{"choices":[{"index":0,"finish_reason":null}]}`)
			if !idleFixtureWait(r.Context(), 10*time.Millisecond) {
				return
			}
		}
	}))
	defer up.Close()
	g := idleTestGateway(t, 0)
	defer g.CloseUpstreams()
	w := httptest.NewRecorder()
	routes := []Route{diagnosticRoute(up.URL), diagnosticRoute(up.URL + "/backup")}
	routes[0].ID, routes[1].ID = 1, 2
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	route, _, text, _, attempts, err := g.ExecuteStream(ctx, w, idleTestRequest(t), routes)
	if err != nil || route == nil || route.ID != 2 || text != "x" || len(attempts) != 2 || attempts[0].Diagnostics.ErrorCode != "upstream_failover_timeout" ||
		attempts[0].Diagnostics.Stream.ProgressEvents != 0 || attempts[0].TTFTMS != nil || strings.Count(w.Body.String(), "[DONE]") != 1 {
		t.Fatalf("empty frames committed or advanced the primary: err=%v attempts=%+v", err, attempts)
	}
}

func TestOpenAIStreamContractToolFieldCompatibility(t *testing.T) {
	a := NewOpenAIAdapter()
	for _, tc := range []struct {
		delta, marker string
		progress      bool
	}{
		{`{"tool_calls":[{"index":0,"id":0}]}`, `"id":0`, false},
		{`{"tool_calls":[{"index":0,"id":9007199254740993,"function":{"name":"read"}}]}`, `"id":9007199254740993`, true},
		{`{"tool_calls":[{"index":0,"function":{"arguments":{"count":9007199254740993}}}]}`, `"arguments":{"count":9007199254740993}`, true},
		{`{"tool_calls":[{"index":0,"id":3,"function":{"arguments":{}}}]}`, `"arguments":{}`, true},
		{`{"function_call":{"arguments":{}}}`, `"arguments":{}`, true},
		{`{"function_call":{"arguments":{"count":9007199254740993}}}`, `"arguments":{"count":9007199254740993}`, true},
	} {
		frame := `{"choices":[{"index":0,"delta":` + tc.delta + `}]}`
		d := a.NewStreamDecoder(Route{}, ChatRequest{Stream: true}, strings.NewReader(diagnosticSSE(frame, frame, "[DONE]")))
		count := 0
		d.(StreamProgressReporter).SetProgressCallback(func() { count++ })
		for i := range 2 {
			data, _, _, valid, done, err := d.Next()
			if err != nil || !valid || done || !strings.Contains(string(data), tc.marker) || count != (i+1)*boolInt(tc.progress) {
				t.Errorf("tool frame %d %s: valid=%v done=%v progress=%d err=%v", i, tc.marker, valid, done, count, err)
				break
			}
		}
		body := strings.Replace(frame, `"delta"`, `"message"`, 1)
		data, _, _, err := a.DecodeChatResponse(Route{}, ChatRequest{}, []byte(body))
		if err != nil || !strings.Contains(string(data), tc.marker) {
			t.Errorf("tool response lost %s: err=%v", tc.marker, err)
		}
	}
}

func TestOpenAIStreamContractCommitBoundary(t *testing.T) {
	const (
		content          = `{"choices":[{"index":0,"delta":{"content":"answer"},"finish_reason":"stop"}]}`
		empty            = `{"choices":[{"index":0,"delta":{},"finish_reason":"content_filter"}]}`
		role             = `{"choices":[{"index":0,"delta":{"role":"assistant"}}]}`
		prelude          = `{"choices":[{"index":0,"delta":{},"finish_reason":null}]}`
		missingDelta     = `{"choices":[{"index":0,"finish_reason":null}]}`
		containers       = `{"choices":[{"index":0,"delta":{"content":null,"annotations":[],"reasoning_details":[],"function_call":{}}}]}`
		missingWithUsage = `{"choices":[{"index":0,"finish_reason":null}],"usage":{"prompt_tokens":17,"completion_tokens":3}}`
		filter           = `{"choices":[],"prompt_filter_results":[{"prompt_index":0}]}`
		withUsage        = `{"choices":[{"index":0,"delta":{"content":null}}],"usage":{"prompt_tokens":17,"completion_tokens":3}}`
		tool             = `{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":7,"function":{"arguments":{"n":9007199254740993}}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":17,"completion_tokens":3}}`
	)
	req := auditRequest(t, `{"model":"client","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hello"}]}`)
	store := testStore(t)
	for _, tc := range []struct {
		name, stream, failure string
		backup, committed     bool
	}{
		{"preamble_single", diagnosticSSE(prelude, filter, content, openAIContractUsage, "[DONE]"), "", false, true},
		{"preamble_backup", diagnosticSSE(filter, prelude, content, openAIContractUsage, "[DONE]"), "", true, true},
		{"empty_fields_single", diagnosticSSE(containers, missingDelta, content, openAIContractUsage, "[DONE]"), "", false, true},
		{"empty_fields_backup", diagnosticSSE(missingWithUsage, containers, content, "[DONE]"), "", true, true},
		{"empty_fields_only", diagnosticSSE(missingWithUsage, containers, "[DONE]"), "upstream_incomplete_response", false, false},
		{"empty_fields_retry", diagnosticSSE(missingWithUsage, containers, "[DONE]"), "upstream_incomplete_response", true, false},
		{"missing_after_commit", diagnosticSSE(content, openAIContractUsage, missingDelta, "[DONE]"), "", true, true},
		{"missing_after_commit_eof", diagnosticSSE(content, openAIContractUsage, missingDelta), "upstream_missing_terminal", true, true},
		{"leading_usage_on_empty_delta", diagnosticSSE(`{"usage":{"prompt_tokens":11,"completion_tokens":1}}`, withUsage, prelude, filter, content, "[DONE]"), "", true, true},
		{"empty_only", diagnosticSSE(withUsage, prelude, filter, "[DONE]"), "upstream_incomplete_response", false, false},
		{"empty_then_retry", diagnosticSSE(withUsage, prelude, filter, "[DONE]"), "upstream_incomplete_response", true, false},
		{"empty_without_terminal", diagnosticSSE(withUsage, prelude), "upstream_missing_terminal", true, false},
		{"empty_then_error", diagnosticSSE(withUsage, filter, `{"type":"error","message":"denied"}`), "upstream_provider_error", true, false},
		{"tool_object", diagnosticSSE(prelude, tool, "[DONE]"), "", true, true},
		{"tool_object_interrupted", diagnosticSSE(tool), "upstream_missing_terminal", true, true},
		{"empty_text_then_stop", diagnosticSSE(openAIContractUsage, `{"choices":[{"index":0,"delta":{"content":""}}]}`, idleFinishChunk, "[DONE]"), "", false, true},
		{"empty_structured_text", diagnosticSSE(openAIContractUsage, `{"choices":[{"index":0,"delta":{"content":[{"type":"text","text":""},{"type":"annotation","signature":"signed"}]}}]}`, "[DONE]"), "upstream_incomplete_response", true, false},
		{"header_only", diagnosticSSE(role, openAIContractUsage, "[DONE]"), "upstream_incomplete_response", true, false},
		{"signature_only", diagnosticSSE(openAIContractUsage, `{"choices":[{"index":0,"delta":{"thought_signature":"signed"}}]}`, "[DONE]"), "upstream_incomplete_response", true, false},
		{"bad_delta_sibling", diagnosticSSE(`{"choices":[{"index":0,"delta":{"content":"answer"},"finish_reason":"stop"},{"delta":false}]}`, openAIContractUsage), "upstream_missing_terminal", true, true},
		{"bad_tool_sibling", diagnosticSSE(`{"choices":[{"index":0,"delta":{"tool_calls":[false,{"function":{"name":"read"}}]},"finish_reason":"tool_calls"}]}`, openAIContractUsage), "upstream_missing_terminal", true, true},
		{"usage_only", diagnosticSSE(openAIContractUsage, "[DONE]"), "upstream_incomplete_response", false, false},
		{"retry_before_commit", diagnosticSSE(openAIContractUsage, "[DONE]"), "upstream_incomplete_response", true, false},
		{"usage_without_done", diagnosticSSE(openAIContractUsage), "upstream_missing_terminal", true, false},
		{"malformed_before_commit", diagnosticSSE(openAIContractUsage, "{"), "upstream_invalid_json", true, false},
		{"empty_shell_before_commit", diagnosticSSE(openAIContractUsage, `{"choices":[{}]}`, "[DONE]"), "upstream_incomplete_response", true, false},
		{"requested_leading_usage", diagnosticSSE(openAIContractUsage, content, "[DONE]"), "", true, true},
		{"latest_leading_usage", diagnosticSSE(`{"usage":{"prompt_tokens":11,"completion_tokens":1}}`, openAIContractUsage, content, "[DONE]"), "", true, true},
		{"inline_replaces_leading_usage", diagnosticSSE(`{"usage":{"prompt_tokens":11,"completion_tokens":1}}`, `{"choices":[{"index":0,"delta":{"content":"answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":17,"completion_tokens":3}}`, "[DONE]"), "", true, true},
		{"tail_replaces_leading_usage", diagnosticSSE(`{"usage":{"prompt_tokens":11,"completion_tokens":1}}`, role, content, openAIContractUsage, "[DONE]"), "", true, true},
		{"usage_after_content", diagnosticSSE(role, content, openAIContractUsage, "[DONE]"), "", true, true},
		{"empty_filtered_choice", diagnosticSSE(role, empty, openAIContractUsage, "[DONE]"), "", true, true},
		{"interrupted_after_commit", diagnosticSSE(content, openAIContractUsage), "upstream_missing_terminal", true, true},
		{"empty_shell_after_commit", diagnosticSSE(content, openAIContractUsage, `{"choices":[null]}`), "upstream_invalid_response", true, true},
		{"provider_error_after_commit", diagnosticSSE(content, openAIContractUsage, `{"error":{"message":"failed"}}`), "upstream_provider_error", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				if r.URL.Path == "/primary/chat/completions" {
					io.WriteString(w, tc.stream)
					return
				}
				if r.URL.Path != "/backup/chat/completions" {
					t.Errorf("unexpected endpoint %q", r.URL.Path)
				}
				io.WriteString(w, diagnosticSSE(`{"choices":[{"index":0,"delta":{"content":"backup"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":2}}`, "[DONE]"))
			}))
			defer up.Close()
			primary := diagnosticRoute(up.URL + "/primary")
			primary.ID = 1
			routes := []Route{primary}
			if tc.backup {
				backup := diagnosticRoute(up.URL + "/backup")
				backup.ID = 2
				routes = append(routes, backup)
			}
			g := testServer(t, store).gateway
			defer g.CloseUpstreams()
			w := httptest.NewRecorder()
			route, usage, text, ttft, attempts, err := g.ExecuteStream(t.Context(), w, req, routes)
			body := w.Body.String()
			if len(attempts) == 0 || attempts[0].Diagnostics == nil || attempts[0].Diagnostics.ErrorCode != tc.failure || (attempts[0].Status == "success") != (tc.failure == "") {
				t.Fatalf("unexpected primary result: attempts=%+v err=%v body=%s", attempts, err, body)
			}
			ev := attempts[0].Diagnostics.Stream
			if ev == nil || !ev.UsageReceived || ev.TerminalReceived != strings.Contains(tc.stream, "[DONE]") || (!tc.committed && (ev.CompletionForwarded || ev.AllChoicesFinished)) {
				t.Fatalf("wrong primary evidence: %+v", ev)
			}
			if !tc.committed {
				if !tc.backup {
					if err == nil || route != nil || ttft != nil || w.Flushed || body != "" || calls.Load() != 1 || w.Header().Get("Content-Type") != "" {
						t.Fatalf("usage committed an empty response: route=%v err=%v body=%s", route, err, body)
					}
					return
				}
				if err != nil || route == nil || route.ID != 2 || calls.Load() != 2 || len(attempts) != 2 || attempts[1].Status != "success" || text != "backup" || value64(usage.InputTokens) != 9 || strings.Contains(body, `"prompt_tokens":17`) || strings.Count(body, "[DONE]") != 1 {
					t.Fatalf("wrong retry result: calls=%d attempts=%+v err=%v text=%q body=%s", calls.Load(), attempts, err, text, body)
				}
				return
			}
			if route == nil || route.ID != 1 || calls.Load() != 1 || len(attempts) != 1 || value64(usage.InputTokens) != 17 || value64(usage.OutputTokens) != 3 || usage.Quality != "real" || strings.Count(body, `"prompt_tokens":17`) != 1 {
				t.Fatalf("unexpected replay or lost trailing usage: calls=%d attempts=%+v usage=%+v err=%v body=%s", calls.Load(), attempts, usage, err, body)
			}
			if strings.HasPrefix(tc.name, "bad_") && (ttft == nil || ev.ProgressEvents != 1 || ev.OutputEvents != 1) {
				t.Fatalf("valid output lost beside an odd field: ttft=%v evidence=%+v", ttft, ev)
			}
			if strings.Contains(tc.stream, tool) && (ttft == nil || !strings.Contains(body, `"id":7`) || !strings.Contains(body, `"arguments":{"n":9007199254740993}`)) {
				t.Fatalf("lost call, exact arguments or first progress: ttft=%v body=%s", ttft, body)
			}
			if strings.Contains(tc.stream, content) && (text != "answer" || strings.Contains(body, "prompt_filter_results") || strings.Contains(body, "annotations")) {
				t.Fatalf("lost answer or forwarded filter preamble: text=%q body=%s", text, body)
			}
			if strings.Count(body, `"usage":`) != 1 || strings.Index(body, `"usage":`) < strings.Index(body, `"finish_reason":`) || (tc.failure == "" && !strings.HasSuffix(body, "data: [DONE]\n\n")) {
				t.Fatalf("early or duplicate usage: %s", body)
			}
			if tc.failure != "" {
				if err == nil || !strings.Contains(body, "stream_interrupted") || strings.Contains(body, "[DONE]") {
					t.Fatalf("interruption reported as success: err=%v body=%s", err, body)
				}
			} else if err != nil || strings.Count(body, "[DONE]") != 1 || strings.Contains(body, `"role":"assistant"`) != strings.Contains(tc.stream, role) || !ev.AllChoicesFinished || !ev.CompletionForwarded {
				t.Fatalf("lost role, finish, or terminal: err=%v evidence=%+v body=%s", err, ev, body)
			}
		})
	}
}

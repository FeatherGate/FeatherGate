package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
)

func diagnosticSSE(events ...string) string {
	return "data: " + strings.Join(events, "\n\ndata: ") + "\n\n"
}

func decoderEvidence(t *testing.T, decoder StreamDecoder) StreamEvidence {
	t.Helper()
	provider, ok := decoder.(streamEvidenceProvider)
	if !ok {
		t.Fatal("decoder does not expose diagnostic evidence")
	}
	evidence := provider.StreamEvidence()
	if evidence.CompletionForwarded {
		t.Fatal("decoder claims executor-owned completion forwarding")
	}
	return evidence
}

func readDiagnosticEvent(t *testing.T, decoder StreamDecoder) {
	t.Helper()
	_, _, _, _, done, err := decoder.Next()
	if err != nil || done {
		t.Fatalf("event read: done=%v err=%v", done, err)
	}
}

func TestAdapterDiagnosticsOpenAIFinishUsageBeforeTerminal(t *testing.T) {
	decoder := NewOpenAIAdapter().NewStreamDecoder(Route{}, ChatRequest{}, strings.NewReader(diagnosticSSE(
		`{"choices":[{"index":0,"delta":{"content":"private content"},"finish_reason":"stop"}]}`,
		`{"choices":[],"usage":{"prompt_tokens":7,"completion_tokens":3}}`,
		`[DONE]`,
	)))
	readDiagnosticEvent(t, decoder)
	evidence := decoderEvidence(t, decoder)
	if evidence.ExpectedChoices != 1 || !evidence.AllChoicesFinished || evidence.UsageReceived || evidence.TerminalReceived || evidence.FinishReasons[0] != "stop" {
		t.Fatalf("finish evidence: %+v", evidence)
	}
	readDiagnosticEvent(t, decoder)
	evidence = decoderEvidence(t, decoder)
	if !evidence.AllChoicesFinished || !evidence.UsageReceived || evidence.TerminalReceived {
		t.Fatalf("usage before terminal evidence: %+v", evidence)
	}
	// Earlier snapshots cannot modify decoder state or acquire later changes.
	evidence.FinishReasons[0] = "private mutation"
	evidence.FinishReasons[1] = "private mutation"
	_, _, _, _, done, err := decoder.Next()
	if err != nil || !done {
		t.Fatalf("terminal read: done=%v err=%v", done, err)
	}
	after := decoderEvidence(t, decoder)
	if !after.TerminalReceived || !after.AllChoicesFinished || len(after.FinishReasons) != 1 || after.FinishReasons[0] != "stop" || evidence.TerminalReceived {
		t.Fatalf("snapshot aliases state: before=%+v after=%+v", evidence, after)
	}
	encoded, _ := json.Marshal(after)
	if strings.Contains(string(encoded), "private") {
		t.Fatalf("content leaked into evidence: %s", encoded)
	}
}

func TestAdapterDiagnosticsOpenAIMultipleChoicesIncomplete(t *testing.T) {
	decoder := NewOpenAIAdapter().NewStreamDecoder(Route{}, ChatRequest{Raw: map[string]json.RawMessage{"n": json.RawMessage(`2`)}}, strings.NewReader(diagnosticSSE(
		`{"choices":[{"index":0,"delta":{},"finish_reason":"function_call"},{"index":1,"delta":{"content":"partial"},"finish_reason":null}],"usage":{"completion_tokens":5}}`,
		`[DONE]`,
	)))
	readDiagnosticEvent(t, decoder)
	evidence := decoderEvidence(t, decoder)
	if evidence.ExpectedChoices != 2 || evidence.AllChoicesFinished || !evidence.UsageReceived || evidence.TerminalReceived || evidence.FinishReasons[0] != "tool_calls" {
		t.Fatalf("incomplete choices evidence: %+v", evidence)
	}
	_, _, _, _, done, err := decoder.Next()
	if err != nil || !done {
		t.Fatalf("existing [DONE] acceptance changed: done=%v err=%v", done, err)
	}
	evidence = decoderEvidence(t, decoder)
	if evidence.AllChoicesFinished || !evidence.TerminalReceived {
		t.Fatalf("terminal falsely finishes incomplete choice: %+v", evidence)
	}
}

func TestAdapterDiagnosticsOpenAIChoiceBounds(t *testing.T) {
	for _, tc := range []struct {
		name, n string
		want    int
	}{
		{"default", "", 1}, {"one", "1", 1}, {"two", "2", 2}, {"max", "128", maxDiagnosticChoices},
		{"zero", "0", 0}, {"negative", "-1", 0}, {"too many", "129", 0}, {"huge", "99999999999999999999999", 0},
		{"fraction", "2.5", 0}, {"string", `"2"`, 0}, {"null", "null", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := make(map[string]json.RawMessage)
			if tc.n != "" {
				raw["n"] = json.RawMessage(tc.n)
			}
			decoder := NewOpenAIAdapter().NewStreamDecoder(Route{}, ChatRequest{Raw: raw}, strings.NewReader(""))
			if evidence := decoderEvidence(t, decoder); evidence.ExpectedChoices != tc.want || evidence.AllChoicesFinished {
				t.Fatalf("invalid expected choice count: %+v", evidence)
			}
		})
	}

	var choices []string
	for index := 0; index < maxDiagnosticChoices+2; index++ {
		choices = append(choices, fmt.Sprintf(`{"index":%d,"delta":{},"finish_reason":"stop"}`, index))
	}
	decoder := NewOpenAIAdapter().NewStreamDecoder(Route{}, ChatRequest{Raw: map[string]json.RawMessage{"n": json.RawMessage(`128`)}}, strings.NewReader(diagnosticSSE(`{"choices":[`+strings.Join(choices, ",")+`]}`)))
	readDiagnosticEvent(t, decoder)
	evidence := decoderEvidence(t, decoder)
	if len(evidence.FinishReasons) != maxDiagnosticChoices || evidence.AllChoicesFinished {
		t.Fatalf("diagnostic choice bound lost: %+v", evidence)
	}

	for _, choice := range []string{
		`{"index":-1,"finish_reason":"stop"}`, `{"index":99999999,"finish_reason":"stop"}`,
		`{"finish_reason":"stop"}`, `{"index":0,"finish_reason":123}`,
		`{"index":0,"finish_reason":"private secret"}`, `{"index":1,"finish_reason":"stop"}`,
		`{"index":0,"finish_reason":"stop"},{"index":0,"finish_reason":"stop"}`,
	} {
		decoder := NewOpenAIAdapter().NewStreamDecoder(Route{}, ChatRequest{}, strings.NewReader(diagnosticSSE(`{"choices":[`+choice+`]}`)))
		readDiagnosticEvent(t, decoder)
		evidence := decoderEvidence(t, decoder)
		encoded, _ := json.Marshal(evidence)
		if evidence.AllChoicesFinished || strings.Contains(string(encoded), "private secret") {
			t.Fatalf("untrusted choice claimed completion or leaked: %s", encoded)
		}
	}
}

func TestAdapterDiagnosticsOpenAIErrorNull(t *testing.T) {
	decoder := NewOpenAIAdapter().NewStreamDecoder(Route{}, ChatRequest{}, strings.NewReader(diagnosticSSE(
		`{"error":null,"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
		`[DONE]`,
	)))
	readDiagnosticEvent(t, decoder)
	_, _, _, _, done, err := decoder.Next()
	if err != nil || !done || !decoderEvidence(t, decoder).TerminalReceived {
		t.Fatalf("error:null treated as provider error: done=%v err=%v", done, err)
	}
}

func TestAdapterDiagnosticsAnthropicMarkers(t *testing.T) {
	decoder := NewAnthropicAdapter().NewStreamDecoder(Route{}, ChatRequest{}, strings.NewReader(diagnosticSSE(
		`{"type":"message_start","message":{"id":"private message ID","usage":{"input_tokens":7}}}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}`,
		`{"type":"message_stop"}`,
	)))
	readDiagnosticEvent(t, decoder)
	if evidence := decoderEvidence(t, decoder); !evidence.UsageReceived || evidence.AllChoicesFinished || evidence.TerminalReceived {
		t.Fatalf("message_start evidence: %+v", evidence)
	}
	readDiagnosticEvent(t, decoder)
	evidence := decoderEvidence(t, decoder)
	if !evidence.AllChoicesFinished || evidence.TerminalReceived || evidence.FinishReasons[0] != "stop" {
		t.Fatalf("message_delta evidence: %+v", evidence)
	}
	evidence.FinishReasons[0] = "private mutation"
	_, _, _, _, done, err := decoder.Next()
	after := decoderEvidence(t, decoder)
	if err != nil || !done || !after.TerminalReceived || after.FinishReasons[0] != "stop" {
		t.Fatalf("message_stop evidence: %+v done=%v err=%v", after, done, err)
	}
	encoded, _ := json.Marshal(after)
	if strings.Contains(string(encoded), "private") {
		t.Fatalf("message data leaked into evidence: %s", encoded)
	}
}

func TestAdapterDiagnosticsGeminiMarkers(t *testing.T) {
	decoder := NewGeminiAdapter().NewStreamDecoder(Route{}, ChatRequest{}, strings.NewReader(diagnosticSSE(
		`{"candidates":[{"index":0,"content":{"parts":[{"text":"private content","thoughtSignature":"private signature"},{"functionCall":{"id":"private ID","name":"private tool","args":{"private":"secret"}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":3}}`,
	)))
	readDiagnosticEvent(t, decoder)
	evidence := decoderEvidence(t, decoder)
	if !evidence.AllChoicesFinished || !evidence.UsageReceived || evidence.TerminalReceived || evidence.FinishReasons[0] != "stop" || evidence.ExpectedChoices != 1 {
		t.Fatalf("candidate finish evidence: %+v", evidence)
	}
	evidence.FinishReasons[0] = "private mutation"
	_, _, _, _, done, err := decoder.Next()
	after := decoderEvidence(t, decoder)
	if err != nil || !done || !after.TerminalReceived || after.FinishReasons[0] != "stop" {
		t.Fatalf("Gemini EOF evidence: %+v done=%v err=%v", after, done, err)
	}
	encoded, _ := json.Marshal(after)
	if strings.Contains(string(encoded), "private") || strings.Contains(string(encoded), "secret") {
		t.Fatalf("native content or signature leaked into evidence: %s", encoded)
	}
}

func TestAdapterDiagnosticsGeminiMultipleChoices(t *testing.T) {
	for _, tc := range []struct {
		name, tail string
		finished   bool
	}{
		{"unfinished", `{"index":1,"content":{"parts":[{"text":"partial"}]}}`, false},
		{"finished", `{"index":1,"finishReason":"MAX_TOKENS"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decoder := NewGeminiAdapter().NewStreamDecoder(Route{}, ChatRequest{}, strings.NewReader(diagnosticSSE(`{"candidates":[{"index":0,"finishReason":"STOP"},`+tc.tail+`]}`)))
			readDiagnosticEvent(t, decoder)
			evidence := decoderEvidence(t, decoder)
			if evidence.ExpectedChoices != 2 || evidence.AllChoicesFinished != tc.finished || evidence.TerminalReceived {
				t.Fatalf("multi-candidate evidence: %+v", evidence)
			}
			_, _, _, _, done, err := decoder.Next()
			if tc.finished {
				if err != nil || !done || !decoderEvidence(t, decoder).TerminalReceived {
					t.Fatalf("finished candidate EOF rejected: done=%v err=%v", done, err)
				}
			} else {
				var protocolErr *protocolDiagnosticError
				if !errors.As(err, &protocolErr) || protocolErr.code != "upstream_incomplete_response" || done || decoderEvidence(t, decoder).TerminalReceived {
					t.Fatalf("unfinished candidate EOF accepted: done=%v err=%v", done, err)
				}
			}
		})
	}
}

func TestAdapterDiagnosticsUsageAloneDoesNotFinish(t *testing.T) {
	for _, tc := range []struct {
		name    string
		adapter Adapter
		stream  string
	}{
		{"OpenAI", NewOpenAIAdapter(), diagnosticSSE(`{"choices":[],"usage":{"prompt_tokens":7,"completion_tokens":3}}`)},
		{"Anthropic", NewAnthropicAdapter(), diagnosticSSE(`{"type":"message_delta","delta":{},"usage":{"input_tokens":7,"output_tokens":3}}`)},
		{"Gemini", NewGeminiAdapter(), diagnosticSSE(`{"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":3}}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decoder := tc.adapter.NewStreamDecoder(Route{}, ChatRequest{Raw: map[string]json.RawMessage{"stream_options": json.RawMessage(`{"include_usage":true}`)}}, strings.NewReader(tc.stream))
			readDiagnosticEvent(t, decoder)
			evidence := decoderEvidence(t, decoder)
			if !evidence.UsageReceived || evidence.AllChoicesFinished || evidence.TerminalReceived || len(evidence.FinishReasons) > 0 {
				t.Fatalf("usage-only event claimed completion: %+v", evidence)
			}
			decoder.Next()
			if evidence := decoderEvidence(t, decoder); evidence.AllChoicesFinished || evidence.TerminalReceived {
				t.Fatalf("usage-only EOF claimed completion: %+v", evidence)
			}
		})
	}
}

func TestAdapterDiagnosticsProviderCodesSanitized(t *testing.T) {
	for _, tc := range []struct {
		name, stream, want string
		adapter            Adapter
	}{
		{"OpenAI code", diagnosticSSE(`{"error":{"code":"invalid_api_key","message":"private secret"}}`), "invalid_api_key", NewOpenAIAdapter()},
		{"OpenAI type", diagnosticSSE(`{"error":{"type":"rate_limit_error","message":"private secret"}}`), "rate_limit_error", NewOpenAIAdapter()},
		{"OpenAI unknown", diagnosticSSE(`{"error":{"code":"private secret","type":"rate_limit_error","message":"private secret"}}`), "unknown", NewOpenAIAdapter()},
		{"OpenAI object", diagnosticSSE(`{"error":{"code":{"private":"secret"},"message":"private secret"}}`), "unknown", NewOpenAIAdapter()},
		{"OpenAI numeric", diagnosticSSE(`{"error":{"code":429,"message":"private secret"}}`), "429", NewOpenAIAdapter()},
		{"OpenAI unknown numeric", diagnosticSSE(`{"error":{"code":987654321,"message":"private secret"}}`), "unknown", NewOpenAIAdapter()},
		{"Anthropic type", diagnosticSSE(`{"type":"error","error":{"type":"overloaded_error","message":"private secret"}}`), "overloaded_error", NewAnthropicAdapter()},
		{"Anthropic unknown", diagnosticSSE(`{"type":"error","error":{"type":"private secret","message":"private secret"}}`), "unknown", NewAnthropicAdapter()},
		{"Anthropic raw", "event: error\ndata: private secret\n\n", "unknown", NewAnthropicAdapter()},
		{"Gemini numeric", diagnosticSSE(`{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"private secret"}}`), "429", NewGeminiAdapter()},
		{"Gemini status", diagnosticSSE(`{"error":{"status":"RESOURCE_EXHAUSTED","message":"private secret"}}`), "resource_exhausted", NewGeminiAdapter()},
		{"Gemini unknown", diagnosticSSE(`{"error":{"code":"private secret","message":"private secret"}}`), "unknown", NewGeminiAdapter()},
		{"Gemini raw", "event: error\ndata: private secret\n\n", "unknown", NewGeminiAdapter()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decoder := tc.adapter.NewStreamDecoder(Route{}, ChatRequest{}, strings.NewReader(tc.stream))
			_, _, _, valid, done, err := decoder.Next()
			var providerErr *providerStreamError
			if !errors.As(err, &providerErr) || valid || done {
				t.Fatalf("provider error classification: valid=%v done=%v err=%v", valid, done, err)
			}
			if providerErr.code != tc.want || strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), "secret") {
				t.Fatalf("provider error not normalized: code=%q err=%v", providerErr.code, err)
			}
		})
	}
}

func TestAdapterDiagnosticsProtocolCodes(t *testing.T) {
	for _, tc := range []struct {
		name, stream, want string
		adapter            Adapter
	}{
		{"OpenAI JSON", diagnosticSSE(`private invalid JSON`), "upstream_invalid_json", NewOpenAIAdapter()},
		{"OpenAI response", diagnosticSSE(`{"choices":{}}`), "upstream_invalid_response", NewOpenAIAdapter()},
		{"OpenAI terminal", "", "upstream_missing_terminal", NewOpenAIAdapter()},
		{"Anthropic JSON", diagnosticSSE(`private invalid JSON`), "upstream_invalid_json", NewAnthropicAdapter()},
		{"Anthropic response", diagnosticSSE(`{"type":"message_start"}`), "upstream_invalid_response", NewAnthropicAdapter()},
		{"Anthropic terminal", "", "upstream_missing_terminal", NewAnthropicAdapter()},
		{"Gemini JSON", diagnosticSSE(`private invalid JSON`), "upstream_invalid_json", NewGeminiAdapter()},
		{"Gemini response", diagnosticSSE(`{"candidates":[{"index":0,"finishReason":"private secret"}]}`), "upstream_invalid_response", NewGeminiAdapter()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decoder := tc.adapter.NewStreamDecoder(Route{}, ChatRequest{}, strings.NewReader(tc.stream))
			_, _, _, _, done, err := decoder.Next()
			var protocolErr *protocolDiagnosticError
			if !errors.As(err, &protocolErr) || protocolErr.code != tc.want || done || strings.Contains(err.Error(), "private") {
				t.Fatalf("protocol error classification: done=%v err=%v", done, err)
			}
			if tc.want == "upstream_missing_terminal" && !errors.Is(err, io.EOF) {
				t.Fatal("missing terminal lost EOF identity")
			}
		})
	}
	reader := NewSSEReader(strings.NewReader("data: too much content\n\n"))
	reader.max = 8
	_, _, err := reader.Next()
	var protocolErr *protocolDiagnosticError
	if !errors.As(err, &protocolErr) || protocolErr.code != "upstream_event_too_large" || err.Error() != "upstream SSE event exceeds size limit" {
		t.Fatalf("SSE size error lost type or message: %v", err)
	}
}

type diagnosticErrorReader struct{ err error }

func (r diagnosticErrorReader) Read([]byte) (int, error) { return 0, r.err }

func TestAdapterDiagnosticsReadErrorsRemainDistinct(t *testing.T) {
	for _, adapter := range []Adapter{NewOpenAIAdapter(), NewAnthropicAdapter(), NewGeminiAdapter()} {
		decoder := adapter.NewStreamDecoder(Route{}, ChatRequest{}, diagnosticErrorReader{err: context.Canceled})
		_, _, _, _, done, err := decoder.Next()
		var protocolErr *protocolDiagnosticError
		if !errors.Is(err, context.Canceled) || errors.As(err, &protocolErr) || done {
			t.Fatalf("%s context error became protocol error: done=%v err=%v", adapter.Protocol(), done, err)
		}
	}
}

func TestAdapterDiagnosticsNonstreamProviderErrors(t *testing.T) {
	for _, tc := range []struct {
		name, valid, invalidField string
		adapter                   Adapter
	}{
		{"OpenAI", `{"choices":[{"index":0,"message":{"role":"assistant","content":"private ignored content"},"finish_reason":"stop"}]}`, "choices", NewOpenAIAdapter()},
		{"Anthropic", `{"type":"message","id":"private ID","content":[{"type":"text","text":"private ignored content"}],"stop_reason":"end_turn"}`, "content", NewAnthropicAdapter()},
		{"Gemini", `{"candidates":[{"index":0,"content":{"parts":[{"text":"private ignored content"}]},"finishReason":"STOP"}]}`, "candidates", NewGeminiAdapter()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, variant := range []struct {
				name, errorJSON, responseType, code, want string
				invalidOutput                             bool
			}{
				{"known error with valid output", `{"code":"rate_limit_exceeded","message":"API key sk-synthetic-provider-secret was rejected","prompt":"private provider secret"}`, "", "", "rate_limit_exceeded", false},
				{"unknown error with valid output", `{"code":"private code secret","message":"API key sk-synthetic-provider-secret was rejected","prompt":"private provider secret"}`, "", "", "unknown", false},
				{"known error with invalid output", `{"code":429,"message":"API key sk-synthetic-provider-secret was rejected","prompt":"private provider secret"}`, "", "", "429", true},
				{"type marker with valid output", "null", "error", "429", "429", false},
				{"type marker with invalid output", "", "error", `"private code secret"`, "unknown", true},
			} {
				t.Run(variant.name, func(t *testing.T) {
					var object map[string]json.RawMessage
					if err := json.Unmarshal([]byte(tc.valid), &object); err != nil {
						t.Fatal(err)
					}
					if variant.errorJSON != "" {
						object["error"] = json.RawMessage(variant.errorJSON)
					}
					if variant.responseType != "" {
						object["type"] = json.RawMessage(`"` + variant.responseType + `"`)
					}
					if variant.code != "" {
						object["code"] = json.RawMessage(variant.code)
					}
					if variant.invalidOutput {
						object[tc.invalidField] = json.RawMessage(`{"private":"secret"}`)
					}
					body, err := json.Marshal(object)
					if err != nil {
						t.Fatal(err)
					}
					payload, usage, text, err := tc.adapter.DecodeChatResponse(Route{}, ChatRequest{}, body)
					var providerErr *providerStreamError
					if !errors.As(err, &providerErr) || !providerErr.nonstream || providerErr.code != variant.want || len(payload) != 0 || text != "" || usage.InputTokens != nil || usage.OutputTokens != nil {
						t.Fatalf("nonstream error did not override output: payload=%s text=%q usage=%+v err=%v", payload, text, usage, err)
					}
					if err.Error() != tc.adapter.Protocol()+" chat response returned an error" {
						t.Fatalf("nonstream error message not static: %v", err)
					}
					var attempt AttemptLog
					failAttempt(&attempt, context.Background(), nil, err, "decode")
					if attempt.Diagnostics.ErrorCode != "upstream_provider_error" || attempt.Diagnostics.ProviderErrorCode != variant.want {
						t.Fatalf("provider response classification lost: %+v", attempt.Diagnostics)
					}
					encoded, _ := json.Marshal(attempt)
					if strings.Contains(string(encoded), "private") || strings.Contains(string(encoded), "secret") {
						t.Fatalf("provider response detail leaked into record: %s", encoded)
					}
				})
			}
			t.Run("null error preserves valid response", func(t *testing.T) {
				var object map[string]json.RawMessage
				if err := json.Unmarshal([]byte(tc.valid), &object); err != nil {
					t.Fatal(err)
				}
				object["error"] = json.RawMessage(`null`)
				body, err := json.Marshal(object)
				if err != nil {
					t.Fatal(err)
				}
				payload, _, text, err := tc.adapter.DecodeChatResponse(Route{}, ChatRequest{}, body)
				if err != nil || len(payload) == 0 || text != "private ignored content" {
					t.Fatalf("error:null invalidated ordinary response: payload=%s text=%q err=%v", payload, text, err)
				}
			})
		})
	}
}

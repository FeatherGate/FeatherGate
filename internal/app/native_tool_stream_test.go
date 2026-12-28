package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

const (
	anthropicStartA         = `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"a","name":"lookup","input":{}}}`
	anthropicStopA          = `{"type":"content_block_stop","index":0}`
	anthropicStartB         = `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"b","name":"read","input":{}}}`
	anthropicStopB          = `{"type":"content_block_stop","index":1}`
	anthropicToolStopReason = `{"type":"message_delta","delta":{"stop_reason":"tool_use"}}`
	anthropicDone           = `{"type":"message_stop"}`
)

func anthropicToolStream(events ...string) *anthropicStreamDecoder {
	return NewAnthropicAdapter().NewStreamDecoder(Route{}, ChatRequest{}, strings.NewReader(diagnosticSSE(events...))).(*anthropicStreamDecoder)
}

func anthropicFragment(index int, value string) string {
	raw, _ := json.Marshal(value)
	return fmt.Sprintf(`{"type":"content_block_delta","index":%d,"delta":{"type":"input_json_delta","partial_json":%s}}`, index, raw)
}

func TestAnthropicToolFinishAgreesAcrossStreamAndResponse(t *testing.T) {
	const input = `{"n":9007199254740993}`
	for _, tc := range []struct{ reason, want string }{
		{"max_tokens", "length"},
		{"model_context_window_exceeded", "length"},
		{"refusal", "content_filter"},
		{"end_turn", "stop"},
		{"stop_sequence", "stop"},
		{"pause_turn", "stop"},
		{"tool_use", "tool_calls"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			reason := `"stop_reason":"` + tc.reason + `"`
			native := `{"type":"message","content":[{"type":"tool_use","id":"a","name":"lookup","input":` + input + `}],` + reason + `}`
			out, _, _, err := NewAnthropicAdapter().DecodeChatResponse(Route{}, ChatRequest{}, []byte(native))
			wantFinish := `"finish_reason":"` + tc.want + `"`
			if err != nil || !strings.Contains(string(out), wantFinish) || !strings.Contains(string(out), "9007199254740993") {
				t.Fatalf("nonstream response=%s err=%v", out, err)
			}
			d := anthropicToolStream(anthropicStartA, anthropicFragment(0, input[:9]), anthropicFragment(0, input[9:]), anthropicStopA,
				`{"type":"message_delta","delta":{},"usage":{"output_tokens":2}}`,
				`{"type":"message_delta","delta":{`+reason+`}}`, anthropicDone)
			chunks := collectProgressOutput(t, d)
			if len(chunks) != 6 || !strings.Contains(chunks[3].data, `"finish_reason":null`) || !strings.Contains(chunks[4].data, wantFinish) || !chunks[5].done {
				t.Fatalf("unexpected completion sequence: %+v", chunks)
			}
			if evidence := d.StreamEvidence(); !evidence.TerminalReceived || !evidence.AllChoicesFinished || !evidence.UsageReceived || evidence.FinishReasons[0] != normalizeDiagnosticFinish(tc.reason) {
				t.Fatalf("inconsistent stream evidence: %+v", evidence)
			}
			// The initial {} can be only a placeholder when generation
			// stops early. It does not imply permission to run the tool.
			empty := anthropicToolStream(anthropicStartA, anthropicStopA, `{"type":"message_delta","delta":{`+reason+`}}`, anthropicDone)
			chunks = collectProgressOutput(t, empty)
			if len(chunks) != 4 || !strings.Contains(chunks[2].data, wantFinish) {
				t.Fatalf("empty tool input changed the stop reason: %+v", chunks)
			}
		})
	}
}

func TestAnthropicTextFinishPreservesNormalStops(t *testing.T) {
	for _, reason := range []string{"end_turn", "stop_sequence", "pause_turn", "new_plain_text_stop"} {
		payload := `{"type":"message","content":[{"type":"text","text":"ok"}],"stop_reason":"` + reason + `"}`
		out, _, text, err := NewAnthropicAdapter().DecodeChatResponse(Route{}, ChatRequest{}, []byte(payload))
		if err != nil || text != "ok" || !strings.Contains(string(out), `"finish_reason":"stop"`) {
			t.Fatalf("reason=%s response=%s err=%v", reason, out, err)
		}
	}
}

func TestAnthropicInitialInputAndEmptyToolArguments(t *testing.T) {
	a := strings.Replace(anthropicStartA, `"input":{}`, `"input":{"n":9007199254740993}`, 1)
	d := anthropicToolStream(a, anthropicStartB, anthropicStopA, anthropicStopB, anthropicToolStopReason, anthropicDone)
	chunks := collectProgressOutput(t, d)
	if len(chunks) != 5 || !strings.Contains(chunks[0].data, `"arguments":"{\"n\":9007199254740993}"`) ||
		!strings.Contains(chunks[1].data, `"arguments":""`) || !strings.Contains(chunks[2].data, `"arguments":"{}"`) ||
		!strings.Contains(chunks[2].data, `"index":1`) || !strings.Contains(chunks[3].data, `"finish_reason":"tool_calls"`) {
		t.Fatalf("tool inputs or indices changed: %+v", chunks)
	}
	// Some compatible providers leave out the empty placeholder.
	a = strings.Replace(anthropicStartA, `,"input":{}`, "", 1)
	d = anthropicToolStream(a, anthropicFragment(0, `{"x":1}`), anthropicStopA, anthropicToolStopReason, anthropicDone)
	collectProgressOutput(t, d)
}

func TestNativeToolArgumentsRequireOneObject(t *testing.T) {
	for _, args := range []string{"", "null", "false", "[]", "1", `"string"`, `{"n":`, `{}{}`, `{} trailing`} {
		call := ToolCall{ID: "a", Type: "function", Function: ToolFunctionCall{Name: "lookup", Arguments: args}}
		in := ChatRequest{Messages: []ChatMessage{{Role: "assistant", ToolCalls: []ToolCall{call}}}}
		for _, adapter := range []Adapter{NewAnthropicAdapter(), NewGeminiAdapter()} {
			req, _, err := adapter.BuildChatRequest(context.Background(), Route{UpstreamModel: "mock"}, in)
			var semantic *adapterSemanticError
			if req != nil || !errors.As(err, &semantic) {
				t.Errorf("%s accepted historical args %q: err=%v", adapter.Protocol(), args, err)
			}
		}
		body := `{"type":"message","content":[{"type":"tool_use","id":"a","name":"lookup","input":` + args + `}],"stop_reason":"tool_use"}`
		if out, _, _, err := NewAnthropicAdapter().DecodeChatResponse(Route{}, ChatRequest{}, []byte(body)); err == nil || len(out) != 0 {
			t.Errorf("accepted invalid output arguments %q: %s", args, out)
		}
	}
}

func TestAnthropicToolFailuresDoNotComplete(t *testing.T) {
	complete := anthropicFragment(0, "{}")
	for name, events := range map[string][]string{
		"orphan":                {complete},
		"missing fragment":      {anthropicStartA, `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta"}}`},
		"unknown fragment":      {anthropicStartA, `{"type":"content_block_delta","index":0,"delta":{"type":"unknown","partial_json":"1"}}`, anthropicStopA},
		"duplicate index":       {anthropicStartA, anthropicStartA},
		"duplicate id":          {anthropicStartA, strings.Replace(anthropicStartB, `"id":"b"`, `"id":"a"`, 1)},
		"invalid initial input": {strings.Replace(anthropicStartA, `"input":{}`, `"input":null`, 1)},
		"missing input":         {strings.Replace(anthropicStartA, `,"input":{}`, "", 1), anthropicStopA},
		"two inputs":            {strings.Replace(anthropicStartA, `"input":{}`, `"input":{"n":1}`, 1), complete},
		"partial object":        {anthropicStartA, anthropicFragment(0, `{"n":`), anthropicStopA},
		"nonobject":             {anthropicStartA, anthropicFragment(0, `null`), anthropicStopA},
		"extra value":           {anthropicStartA, complete, complete, anthropicStopA},
		"duplicate stop":        {anthropicStartA, complete, anthropicStopA, anthropicStopA},
		"late input":            {anthropicStartA, complete, anthropicStopA, complete},
		"open block":            {anthropicStartA, complete, anthropicToolStopReason},
		"missing tool":          {anthropicToolStopReason},
		"missing stop reason":   {anthropicStartA, complete, anthropicStopA, anthropicDone},
		"unknown stop reason":   {anthropicStartA, complete, anthropicStopA, `{"type":"message_delta","delta":{"stop_reason":"unknown"}}`},
	} {
		t.Run(name, func(t *testing.T) {
			d := anthropicToolStream(append(events, anthropicToolStopReason, anthropicDone)...)
			for range len(events) + 2 {
				data, _, _, valid, done, err := d.Next()
				if done || strings.Contains(string(data), `"finish_reason":"tool_calls"`) {
					t.Fatalf("invalid call completed: data=%s done=%t", data, done)
				}
				if err != nil {
					var p *protocolDiagnosticError
					if !errors.As(err, &p) || (p.code != "upstream_invalid_response" && p.code != "upstream_incomplete_response") || valid || len(data) != 0 || d.StreamEvidence().TerminalReceived {
						t.Fatalf("invalid failure: error=%v data=%s valid=%t", err, data, valid)
					}
					return
				}
			}
			t.Fatal("invalid tool input did not fail")
		})
	}
}

func TestAnthropicParallelToolInputBudgetAcrossClosedBlocks(t *testing.T) {
	const half = maxSSEEventBytes / 2
	input := `{"s":"` + strings.Repeat("x", half-len(`{"s":""}`)) + `"}`
	events := []string{anthropicStartA, anthropicStartB, anthropicFragment(0, input), anthropicStopA, anthropicFragment(1, input)}
	d := anthropicToolStream(append(events, anthropicStopB, anthropicToolStopReason, anthropicDone)...)
	collectProgressOutput(t, d)
	if d.argumentBytes != maxSSEEventBytes || d.blocks[0].arguments.Cap() != 0 || d.blocks[1].arguments.Cap() != 0 {
		t.Fatalf("bytes=%d retained=%d/%d", d.argumentBytes, d.blocks[0].arguments.Cap(), d.blocks[1].arguments.Cap())
	}
	d = anthropicToolStream(append(events, anthropicFragment(1, " "), anthropicStopB, anthropicToolStopReason, anthropicDone)...)
	for range 4 {
		readDiagnosticEvent(t, d)
	}
	requireToolStreamLimit(t, d)
}

func requireToolStreamLimit(t *testing.T, d StreamDecoder) {
	t.Helper()
	data, _, _, valid, done, err := d.Next()
	var p *protocolDiagnosticError
	if !errors.As(err, &p) || p.code != "upstream_event_too_large" || valid || done || len(data) != 0 {
		t.Fatalf("expected bounded failure, got data=%d valid=%t done=%t error=%v", len(data), valid, done, err)
	}
}

func TestNativeToolStreamMetadataLimits(t *testing.T) {
	a := strings.Replace(anthropicStartA, `"id":"a"`, `"id":"`+strings.Repeat("a", maxSSEEventBytes/2)+`"`, 1)
	b := strings.Replace(anthropicStartB, `"id":"b"`, `"id":"`+strings.Repeat("b", maxSSEEventBytes/2+1)+`"`, 1)
	d := anthropicToolStream(a, b)
	readDiagnosticEvent(t, d)
	requireToolStreamLimit(t, d)
	var events []string
	for i := 0; i <= maxAnthropicStreamBlocks; i++ {
		events = append(events, fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":{"type":"text","text":""}}`, i))
	}
	requireToolStreamLimit(t, anthropicToolStream(events...))
	events = nil
	for i := 0; i <= maxDiagnosticChoices; i++ {
		events = append(events, fmt.Sprintf(`{"candidates":[{"index":%d,"finishReason":"STOP"}]}`, i))
	}
	gemini := geminiTestStream(events...)
	for range maxDiagnosticChoices {
		readDiagnosticEvent(t, gemini)
	}
	requireToolStreamLimit(t, gemini)
}

func TestGeminiFinishedToolsReleaseBuffersAndPreserveReplay(t *testing.T) {
	d := geminiTestStream(
		`{"candidates":[{"content":{"parts":[{"thoughtSignature":"opaque","functionCall":{"name":"f","args":{"n":9007199254740993}}}]}}]}`,
		`{"candidates":[{"finishReason":"STOP"}]}`,
	).(*geminiStreamDecoder)
	tool := geminiReadChunk(t, d).Choices[0].Delta.Tools[0]
	replay := geminiReadChunk(t, d).Choices[0].Delta.Replay
	state := d.candidates[0]
	if !state.finished || state.parts != nil || state.callIDs != nil || state.seenCallIDs != nil {
		t.Fatal("finished candidate retained native parts or call metadata")
	}
	msg := ChatMessage{Role: "assistant", ToolCalls: []ToolCall{{ID: tool.ID, Type: "function", Function: tool.Function}}, Extensions: map[string]json.RawMessage{"gateway_gemini_parts": replay}}
	if native, err := geminiReplayForMessage(msg); err != nil || native == nil || tool.Function.Arguments != `{"n":9007199254740993}` {
		t.Fatalf("lost signed tool replay: args=%q replay=%s err=%v", tool.Function.Arguments, replay, err)
	}
	msg.ToolCalls[0].Function.Arguments = `{"n":9007199254740992}`
	if _, err := geminiReplayForMessage(msg); err == nil {
		t.Fatal("accepted changed tool replay")
	}
}

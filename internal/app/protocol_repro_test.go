package app

// Synthetic, local-only regression probes for the original audit scenarios.
import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestProtocolAuditErrorEventNameDoesNotTriggerMultimodalRetry(t *testing.T) {
	var calls, nonstreamCalls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var request struct {
			Stream bool `json:"stream"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		if request.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "event: error\ndata: {\"type\":\"rate_limit_error\",\"message\":\"synthetic\"}\n\n")
			return
		}
		nonstreamCalls.Add(1)
		io.WriteString(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"retried"},"finish_reason":"stop"}]}`)
	}))
	defer up.Close()
	in := auditRequest(t, `{"model":"m","stream":true,"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,`+testPNGBase64+`"}}]}]}`)
	route := Route{ProviderProtocol: ProtocolOpenAI, ProviderBaseURL: up.URL, UpstreamModel: "model", ProviderStatus: "ready", ProviderAPIKey: "mock", Enabled: true, Available: true, Capabilities: Capabilities{InputImage: CapabilitySupported, OutputText: CapabilitySupported}}
	g := testServer(t, testStore(t)).gateway
	w := httptest.NewRecorder()
	_, _, _, _, attempts, err := g.ExecuteStream(context.Background(), w, in, []Route{route})
	if err == nil || calls.Load() != 1 || nonstreamCalls.Load() != 0 || len(attempts) != 1 || w.Body.Len() != 0 {
		t.Fatalf("calls=%d nonstream=%d attempts=%+v err=%v body=%s", calls.Load(), nonstreamCalls.Load(), attempts, err, w.Body.String())
	}
	if attempts[0].Diagnostics == nil || attempts[0].Diagnostics.ErrorCode != "upstream_provider_error" || attempts[0].Diagnostics.ErrorStage != "first_event" {
		t.Fatalf("explicit provider error misclassified: %+v", attempts[0].Diagnostics)
	}
	d := NewOpenAIAdapter().NewStreamDecoder(Route{}, ChatRequest{}, strings.NewReader("event: error\ndata: {\"type\":\"rate_limit_error\"}\n\n"))
	_, _, _, _, _, err = d.Next()
	var providerErr *providerStreamError
	if err == nil || !errors.As(err, &providerErr) {
		t.Fatalf("explicit error event was not classified as provider error: %v", err)
	}
}

func TestProtocolAuditAnthropicToolBuilderRejectsExcessAcrossEvents(t *testing.T) {
	var stream strings.Builder
	stream.WriteString("event: content_block_start\ndata: {\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"c\",\"name\":\"f\",\"input\":{}}}\n\n")
	fragment := strings.Repeat("x", 256<<10)
	for i := 0; i < 12; i++ {
		data, _ := json.Marshal(map[string]any{"index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": fragment}})
		stream.WriteString("event: content_block_delta\ndata: " + string(data) + "\n\n")
	}
	d := NewAnthropicAdapter().NewStreamDecoder(Route{}, ChatRequest{}, strings.NewReader(stream.String())).(*anthropicStreamDecoder)
	readDiagnosticEvent(t, d)
	for i := 0; i < maxSSEEventBytes/len(fragment); i++ {
		readDiagnosticEvent(t, d)
	}
	data, _, _, valid, done, err := d.Next()
	var protocolErr *protocolDiagnosticError
	if !errors.As(err, &protocolErr) || protocolErr.code != "upstream_event_too_large" || len(data) != 0 || valid || done {
		t.Fatalf("over-limit fragment: data=%d valid=%t done=%t err=%v", len(data), valid, done, err)
	}
	if n := d.blocks[0].arguments.Len(); n > maxSSEEventBytes {
		t.Fatalf("retained %d bytes after rejecting fragment", n)
	}
}

func TestProtocolAuditAnthropicMaxTokensToolCallNonstream(t *testing.T) {
	payload := []byte(`{"id":"m","type":"message","content":[{"type":"tool_use","id":"c","name":"f","input":{}}],"stop_reason":"max_tokens","usage":{"input_tokens":1,"output_tokens":1}}`)
	out, _, _, err := NewAnthropicAdapter().DecodeChatResponse(Route{}, ChatRequest{Model: "m"}, payload)
	if err != nil || !strings.Contains(string(out), `"finish_reason":"length"`) {
		t.Fatalf("out=%s err=%v", out, err)
	}
	if got := anthropicFinish("max_tokens", true); got != "length" {
		t.Fatalf("finish with tool block=%s", got)
	}
}

func TestProtocolAuditNumberLossPaths(t *testing.T) {
	call := ToolCall{ID: "c", Type: "function", Function: ToolFunctionCall{Name: "f", Arguments: `{"n":9007199254740993}`}}
	a, _, _, err := anthropicMessages([]ChatMessage{{Role: "assistant", ToolCalls: []ToolCall{call}}})
	if err != nil {
		t.Fatal(err)
	}
	ab, _ := json.Marshal(a)
	if !strings.Contains(string(ab), `"input":{"n":9007199254740993}`) {
		t.Fatalf("anthropic result=%s", ab)
	}
	gb, _ := json.Marshal(geminiFunctionResponseValue(`{"n":9007199254740993}`))
	if string(gb) != `{"n":9007199254740993}` {
		t.Fatalf("Gemini result number changed=%s", gb)
	}
	g, _, _, err := geminiContents([]ChatMessage{{Role: "assistant", ToolCalls: []ToolCall{call}}})
	if err != nil {
		t.Fatal(err)
	}
	good, _ := json.Marshal(g)
	if !strings.Contains(string(good), `9007199254740993`) {
		t.Fatalf("Gemini argument preservation regressed=%s", good)
	}
}

func TestProtocolAuditGeminiToolResponseShapes(t *testing.T) {
	calls := []ToolCall{{ID: "a", Type: "function", Function: ToolFunctionCall{Name: "fa", Arguments: `{}`}}, {ID: "b", Type: "function", Function: ToolFunctionCall{Name: "fb", Arguments: `{}`}}}
	contents, _, _, err := geminiContents([]ChatMessage{{Role: "user", Content: "hi"}, {Role: "assistant", ToolCalls: calls}, {Role: "tool", ToolCallID: "a", Content: `null`}, {Role: "tool", ToolCallID: "b", Content: `{"ok":true}`}})
	if err != nil {
		t.Fatal(err)
	}
	if len(contents) != 3 || contents[1]["role"] != "model" || contents[2]["role"] != "user" {
		t.Fatalf("parallel tool responses must share one user turn: %+v", contents)
	}
	parts, ok := contents[2]["parts"].([]any)
	if !ok || len(parts) != 2 {
		t.Fatalf("expected both tool responses in one user turn: %+v", contents[2])
	}
	for i, want := range []string{`{"functionResponse":{"id":"a","name":"fa","response":{"result":"null"}}}`, `{"functionResponse":{"id":"b","name":"fb","response":{"ok":true}}}`} {
		part, err := json.Marshal(parts[i])
		if err != nil || string(part) != want {
			t.Fatalf("tool response %d = %s, want %s; err=%v", i, part, want, err)
		}
	}
	b, _ := json.Marshal(contents)
	if strings.Contains(string(b), `"response":null`) {
		t.Fatalf("null result=%s", b)
	}
}

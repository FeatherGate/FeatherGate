package app

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

func TestRecheckAnthropicExactToolArgumentsOnWire(t *testing.T) {
	const args = `{"n":9007199254740993,"nested":[18446744073709551615,{"d":-0.1234567890123456789,"e":1e400}]}`
	call := ToolCall{ID: "c", Type: "function", Function: ToolFunctionCall{Name: "f", Arguments: args}}
	in := ChatRequest{Messages: []ChatMessage{{Role: "assistant", ToolCalls: []ToolCall{call}}, {Role: "tool", ToolCallID: "c", Content: "ok"}}}
	req, _, err := NewAnthropicAdapter().BuildChatRequest(context.Background(), Route{UpstreamModel: "mock"}, in)
	if err != nil {
		t.Fatal(err)
	}
	defer req.Body.Close()
	b, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"input":`+args) {
		t.Fatalf("unexpected output: %s", b)
	}
}

func TestRecheckGeminiNullResponseWrappedAsOriginalText(t *testing.T) {
	for _, input := range []string{"null", " \tnull\n", "null {}"} {
		b, err := json.Marshal(geminiFunctionResponseValue(input))
		if err != nil {
			t.Fatal(err)
		}
		var obj map[string]string
		if err := json.Unmarshal(b, &obj); err != nil || len(obj) != 1 || obj["result"] != input {
			t.Fatalf("input=%q response=%s err=%v", input, b, err)
		}
	}
}

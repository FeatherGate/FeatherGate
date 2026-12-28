package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

func geminiTestStream(events ...string) StreamDecoder {
	return NewGeminiAdapter().NewStreamDecoder(Route{}, ChatRequest{Model: "client-model"}, strings.NewReader("data: "+strings.Join(events, "\n\ndata: ")+"\n\n"))
}

type geminiTestChunk struct {
	Choices []struct {
		Index int `json:"index"`
		Delta struct {
			Role    string `json:"role"`
			Content string `json:"content"`
			Tools   []struct {
				Index    int              `json:"index"`
				ID       string           `json:"id"`
				Function ToolFunctionCall `json:"function"`
			} `json:"tool_calls"`
			Replay json.RawMessage `json:"gateway_gemini_parts"`
		} `json:"delta"`
		Finish *string `json:"finish_reason"`
	} `json:"choices"`
}

func geminiReadChunk(t *testing.T, decoder StreamDecoder) geminiTestChunk {
	t.Helper()
	data, _, _, valid, done, err := decoder.Next()
	if err != nil || !valid || done {
		t.Fatalf("chunk: valid=%v done=%v err=%v data=%s", valid, done, err, data)
	}
	var chunk geminiTestChunk
	if err := json.Unmarshal(data, &chunk); err != nil {
		t.Fatal(err)
	}
	return chunk
}

func geminiDecodedAssistant(t *testing.T, native string) ChatMessage {
	t.Helper()
	body, _, _, err := NewGeminiAdapter().DecodeChatResponse(Route{}, ChatRequest{Model: "client-model"}, []byte(native))
	if err != nil {
		t.Fatal(err)
	}
	var completion struct {
		Choices []struct {
			Message ChatMessage `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &completion); err != nil || len(completion.Choices) != 1 {
		t.Fatalf("decode completion: %v %s", err, body)
	}
	return completion.Choices[0].Message
}

func TestGeminiSignedTextReplayPreservesOrderedNativeParts(t *testing.T) {
	native := `{"candidates":[{"index":0,"content":{"parts":[{"text":"summary","thought":true,"thoughtSignature":"summary-sig"},{"text":"Hello "},{"text":"world","thoughtSignature":"answer-sig"},{"text":"","thoughtSignature":"trailing-sig"}]},"finishReason":"STOP"}]}`
	message := geminiDecodedAssistant(t, native)
	if message.Content != "Hello world" {
		t.Fatalf("visible answer=%#v", message.Content)
	}
	if !strings.Contains(string(message.Extensions["gateway_gemini_parts"]), `"thoughtSignature":"answer-sig"`) {
		t.Fatalf("signature extension missing: %#v", message.Extensions)
	}
	req := ChatRequest{Model: "client-model", Messages: []ChatMessage{{Role: "user", Content: "hello"}, message, {Role: "user", Content: "continue"}}}
	built, _, err := NewGeminiAdapter().BuildChatRequest(context.Background(), Route{UpstreamModel: "gemini-3-flash"}, req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(built.Body)
	var actual struct {
		Contents []struct {
			Parts []json.RawMessage `json:"parts"`
		} `json:"contents"`
	}
	var expected geminiResponse
	if err := json.Unmarshal(body, &actual); err != nil {
		t.Fatal(err)
	}
	json.Unmarshal([]byte(native), &expected)
	if len(actual.Contents) != 3 || !reflect.DeepEqual(actual.Contents[1].Parts, expected.Candidates[0].Content.Parts) {
		t.Fatalf("native signature-bearing parts changed during replay: %s", body)
	}
}

func TestGeminiStreamingSignatureOnEmptyFinalTextIsPreserved(t *testing.T) {
	decoder := geminiTestStream(
		`{"candidates":[{"index":0,"content":{"parts":[{"text":"hidden summary","thought":true}]}}]}`,
		`{"candidates":[{"index":0,"content":{"parts":[{"text":"Visible "}]}}]}`,
		`{"candidates":[{"index":0,"content":{"parts":[{"text":"answer"}]}}]}`,
		`{"candidates":[{"index":0,"content":{"parts":[{"text":"","thoughtSignature":"opaque-final"}]},"finishReason":"STOP"}]}`,
	)
	var visible strings.Builder
	var replay json.RawMessage
	for i := 0; i < 4; i++ {
		chunk := geminiReadChunk(t, decoder)
		visible.WriteString(chunk.Choices[0].Delta.Content)
		if len(chunk.Choices[0].Delta.Replay) != 0 {
			replay = chunk.Choices[0].Delta.Replay
			if i != 3 {
				t.Fatal("incomplete replay extension emitted before finish")
			}
		}
	}
	if visible.String() != "Visible answer" {
		t.Fatalf("visible text=%q", visible.String())
	}
	message := ChatMessage{Role: "assistant", Content: visible.String(), Extensions: map[string]json.RawMessage{"gateway_gemini_parts": replay}}
	native, err := geminiReplayForMessage(message)
	if err != nil || len(native.Parts) != 4 {
		t.Fatalf("stream replay: %#v %v", native, err)
	}
	if string(native.Parts[3]) != `{"text":"","thoughtSignature":"opaque-final"}` {
		t.Fatalf("final signature changed: %s", native.Parts[3])
	}
	_, _, _, valid, done, err := decoder.Next()
	if err != nil || valid || !done {
		t.Fatalf("completed EOF valid=%v done=%v err=%v", valid, done, err)
	}
}

func TestGeminiStreamMaintainsIndependentCandidateToolState(t *testing.T) {
	decoder := geminiTestStream(
		`{"candidates":[{"index":0,"content":{"parts":[{"functionCall":{"id":"a","name":"alpha","args":{"x":1}}},{"functionCall":{"id":"b","name":"beta","args":{}}}]}},{"index":1,"content":{"parts":[{"functionCall":{"name":"other","args":{}}}]}}]}`,
		`{"candidates":[{"index":0,"content":{"parts":[{"functionCall":{"name":"gamma","args":{"value":2}}}]}}]}`,
		`{"candidates":[{"index":1,"finishReason":"STOP"}]}`,
		`{"candidates":[{"index":0,"finishReason":"STOP"}]}`,
	)
	first := geminiReadChunk(t, decoder)
	if len(first.Choices) != 2 || len(first.Choices[0].Delta.Tools) != 2 || first.Choices[0].Delta.Tools[0].Index != 0 || first.Choices[0].Delta.Tools[1].Index != 1 || first.Choices[1].Delta.Tools[0].Index != 0 {
		t.Fatalf("parallel call indexes invalid: %#v", first)
	}
	if first.Choices[0].Delta.Role != "assistant" || first.Choices[1].Delta.Role != "assistant" {
		t.Fatal("each candidate needs its own initial role")
	}
	second := geminiReadChunk(t, decoder)
	if second.Choices[0].Delta.Role != "" || second.Choices[0].Delta.Tools[0].Index != 2 || second.Choices[0].Delta.Tools[0].ID == first.Choices[1].Delta.Tools[0].ID {
		t.Fatalf("later call lost per-candidate state: %#v", second)
	}
	for _, index := range []int{1, 0} {
		finish := geminiReadChunk(t, decoder)
		if finish.Choices[0].Index != index || finish.Choices[0].Finish == nil || *finish.Choices[0].Finish != "tool_calls" {
			t.Fatalf("separate finish lost tool history: %#v", finish)
		}
	}
	_, _, _, valid, done, err := decoder.Next()
	if err != nil || valid || !done {
		t.Fatalf("terminal state: valid=%v done=%v err=%v", valid, done, err)
	}
}

func TestGeminiStreamAllCandidatesMustFinish(t *testing.T) {
	for _, events := range [][]string{
		{`{"candidates":[{"index":0,"content":{"parts":[{"text":"partial"}]}}]}`},
		{`{"candidates":[{"index":0,"content":{"parts":[{"text":"finished"}]},"finishReason":"STOP"},{"index":1,"content":{"parts":[{"text":"partial"}]}}]}`},
		{`{"candidates":[{"index":0,"content":{"parts":[{"functionCall":{"id":"a","name":"alpha","args":{}}}]}}]}`},
	} {
		decoder := geminiTestStream(events...)
		geminiReadChunk(t, decoder)
		_, _, _, _, done, err := decoder.Next()
		if err == nil || done {
			t.Fatalf("unfinished candidate accepted: done=%v err=%v", done, err)
		}
	}
}

func TestGeminiPromptBlockAndTrailingUsageComplete(t *testing.T) {
	decoder := NewGeminiAdapter().NewStreamDecoder(Route{}, ChatRequest{Model: "m", Raw: map[string]json.RawMessage{"stream_options": json.RawMessage(`{"include_usage":true}`)}}, strings.NewReader("data: "+`{"promptFeedback":{"blockReason":"SAFETY"}}`+"\n\ndata: "+`{"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":0}}`+"\n\n"))
	chunk := geminiReadChunk(t, decoder)
	if chunk.Choices[0].Finish == nil || *chunk.Choices[0].Finish != "content_filter" {
		t.Fatalf("prompt block lost: %#v", chunk)
	}
	data, _, usage, valid, done, err := decoder.Next()
	if err != nil || valid || done || usage == nil || *usage.InputTokens != 5 || !strings.Contains(string(data), `"choices":[]`) {
		t.Fatalf("trailing usage: valid=%v done=%v err=%v data=%s", valid, done, err, data)
	}
	_, _, _, _, done, err = decoder.Next()
	if err != nil || !done {
		t.Fatalf("blocked EOF: done=%v err=%v", done, err)
	}
}

func TestGeminiUsageOnlyCannotCommitStream(t *testing.T) {
	decoder := NewGeminiAdapter().NewStreamDecoder(Route{}, ChatRequest{Model: "m", Raw: map[string]json.RawMessage{"stream_options": json.RawMessage(`{"include_usage":true}`)}}, strings.NewReader("data: "+`{"usageMetadata":{"promptTokenCount":5}}`+"\n\n"))
	_, _, _, valid, done, err := decoder.Next()
	if err != nil || valid || done {
		t.Fatalf("usage-only stream could commit: valid=%v done=%v err=%v", valid, done, err)
	}
	_, _, _, valid, done, err = decoder.Next()
	if err != nil || valid || !done {
		t.Fatalf("usage-only EOF: valid=%v done=%v err=%v", valid, done, err)
	}
}

func TestGeminiExplicitProviderErrorsAreClassifiedAndSanitized(t *testing.T) {
	for _, stream := range []string{
		"data: " + `{"error":{"code":429,"message":"private provider detail","status":"RESOURCE_EXHAUSTED"}}` + "\n\n",
		"event: error\ndata: private provider detail\n\n",
	} {
		decoder := NewGeminiAdapter().NewStreamDecoder(Route{}, ChatRequest{}, strings.NewReader(stream))
		_, _, _, valid, done, err := decoder.Next()
		var providerErr *providerStreamError
		if !errors.As(err, &providerErr) || valid || done || strings.Contains(err.Error(), "private provider") {
			t.Fatalf("provider error not safely classified: valid=%v done=%v err=%v", valid, done, err)
		}
	}
	_, _, _, err := NewGeminiAdapter().DecodeChatResponse(Route{}, ChatRequest{}, []byte(`{"error":{"message":"private provider detail"},"candidates":[{"content":{"parts":[{"text":"ignored"}]},"finishReason":"STOP"}]}`))
	if err == nil || strings.Contains(err.Error(), "private provider") {
		t.Fatalf("nonstream provider error ignored or exposed: %v", err)
	}
}

func TestGeminiRejectsUnsupportedFunctionArgumentFragments(t *testing.T) {
	// GenerateContent uses complete object-valued args. Do not borrow fragment
	// semantics from Interactions/Vertex or silently discard partialArgs.
	for _, call := range []string{
		`{"name":"f","args":"{\\\"x\\\":"}`,
		`{"name":"f","args":[]}`,
		`{"name":"f","args":null}`,
		`{"name":"f","args":1}`,
		`{"name":"f","partialArgs":[{"jsonPath":"$.x","stringValue":"partial"}]}`,
		`{"name":"f","args":{},"willContinue":true}`,
		`{"name":"f","args":{},"willContinue":false}`,
	} {
		raw := json.RawMessage(`{"functionCall":` + call + `}`)
		if _, _, err := decodeGeminiPart(raw); err == nil {
			t.Fatalf("unsupported call accepted: %s", raw)
		}
	}
	part, ok, err := decodeGeminiPart(json.RawMessage(`{"functionCall":{"name":"f"}}`))
	if err != nil || !ok || string(part.call.Args) != "{}" {
		t.Fatalf("documented omitted args unsupported: %#v %v", part, err)
	}
}

func TestGeminiRejectsDuplicateCompleteCallsAndPostFinishContent(t *testing.T) {
	for _, events := range [][]string{
		{`{"candidates":[{"content":{"parts":[{"functionCall":{"id":"same","name":"f","args":{}}}]}}]}`, `{"candidates":[{"content":{"parts":[{"functionCall":{"id":"same","name":"f","args":{"x":1}}}]}}]}`},
		{`{"candidates":[{"content":{"parts":[{"text":"done"}]},"finishReason":"STOP"}]}`, `{"candidates":[{"content":{"parts":[{"text":"late"}]}}]}`},
	} {
		decoder := geminiTestStream(events...)
		geminiReadChunk(t, decoder)
		_, _, _, _, done, err := decoder.Next()
		if err == nil || done {
			t.Fatalf("invalid continuation accepted: done=%v err=%v", done, err)
		}
	}
}

func TestGeminiToolFinishPreservesLengthAndSafety(t *testing.T) {
	for _, test := range []struct{ native, want string }{{"MAX_TOKENS", "length"}, {"SAFETY", "content_filter"}, {"STOP", "tool_calls"}} {
		decoder := geminiTestStream(`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"f","args":{}}}]}}]}`, `{"candidates":[{"finishReason":"`+test.native+`"}]}`)
		geminiReadChunk(t, decoder)
		last := geminiReadChunk(t, decoder)
		if last.Choices[0].Finish == nil || *last.Choices[0].Finish != test.want {
			t.Fatalf("%s with calls mapped to %#v", test.native, last)
		}
	}
	for _, reason := range []string{"MALFORMED_FUNCTION_CALL", "FINISH_REASON_UNSPECIFIED", "UNEXPECTED_TOOL_CALL", "unknown"} {
		decoder := geminiTestStream(`{"candidates":[{"finishReason":"` + reason + `"}]}`)
		if _, _, _, _, _, err := decoder.Next(); err == nil {
			t.Fatalf("unsuccessful finish accepted: %s", reason)
		}
	}
}

func TestGeminiSignedToolReplayKeepsNativeIDsAndSafeguards(t *testing.T) {
	for _, nativeID := range []string{"", `"id":"provider-call",`} {
		message := geminiDecodedAssistant(t, `{"candidates":[{"index":0,"content":{"parts":[{"thoughtSignature":"opaque-call","functionCall":{`+nativeID+`"name":"lookup","args":{"number":9007199254740993,"other":1}}}]},"finishReason":"STOP"}]}`)
		message.ToolCalls[0].Function.Arguments = `{"other":1,"number":9007199254740993}`
		request := ChatRequest{Model: "m", Messages: []ChatMessage{{Role: "user", Content: "lookup"}, message, {Role: "tool", ToolCallID: message.ToolCalls[0].ID, Content: `{"found":true}`}}}
		built, _, err := NewGeminiAdapter().BuildChatRequest(context.Background(), Route{UpstreamModel: "gemini-2.5-flash"}, request)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(built.Body)
		if !strings.Contains(string(body), `"thoughtSignature":"opaque-call"`) || !strings.Contains(string(body), `9007199254740993`) {
			t.Fatalf("native signature or large number lost: %s", body)
		}
		if nativeID == "" && strings.Contains(string(body), `"id":`) {
			t.Fatalf("invented ID inserted into signed native history: %s", body)
		}
		for _, route := range []Route{{UpstreamModel: "gemini-3-flash"}, {UpstreamModel: "gemini-2.5-flash"}} {
			request.ReasoningEffort = "high"
			if _, _, err := NewGeminiAdapter().BuildChatRequest(context.Background(), route, request); err == nil {
				t.Fatalf("unsupported reasoning tool continuation allowed: %s", route.UpstreamModel)
			}
		}
		request.ReasoningEffort = ""
		if _, _, err := NewGeminiAdapter().BuildChatRequest(context.Background(), Route{UpstreamModel: "gemini-3-flash"}, request); err == nil {
			t.Fatal("Gemini 3 tool-loop guard removed")
		}
	}
}

func TestGeminiReplayRejectsMismatchedOrForeignContent(t *testing.T) {
	base := geminiDecodedAssistant(t, `{"candidates":[{"content":{"parts":[{"text":"answer","thoughtSignature":"opaque"}]},"finishReason":"STOP"}]}`)
	for _, test := range []struct{ name, role, content, replay string }{
		{"different text", "assistant", "changed", string(base.Extensions["gateway_gemini_parts"])},
		{"wrong role", "user", "answer", string(base.Extensions["gateway_gemini_parts"])},
		{"unknown version", "assistant", "answer", `{"version":2,"parts":[{"text":"answer","thoughtSignature":"opaque"}]}`},
		{"unknown metadata", "assistant", "answer", `{"version":1,"parts":[{"text":"answer","thoughtSignature":"opaque"}],"extra":true}`},
		{"nontext media", "assistant", "answer", `{"version":1,"parts":[{"inlineData":{"mimeType":"image/png","data":"x"},"thoughtSignature":"opaque"}]}`},
		{"no signature", "assistant", "answer", `{"version":1,"parts":[{"text":"answer"}]}`},
		{"extra hidden call", "assistant", "answer", `{"version":1,"parts":[{"text":"answer","thoughtSignature":"opaque"},{"functionCall":{"name":"hidden","args":{}}}]}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			m := ChatMessage{Role: test.role, Content: test.content, Extensions: map[string]json.RawMessage{"gateway_gemini_parts": json.RawMessage(test.replay)}}
			if _, err := geminiReplayForMessage(m); err == nil {
				t.Fatal("mismatched native history accepted")
			}
		})
	}
	for _, adapter := range []Adapter{NewOpenAIAdapter(), NewAnthropicAdapter()} {
		if _, _, err := adapter.BuildChatRequest(context.Background(), Route{UpstreamModel: "other"}, ChatRequest{Model: "m", Messages: []ChatMessage{base}}); err == nil {
			t.Fatalf("Gemini extension crossed protocol into %s", adapter.Protocol())
		}
	}
}

func TestGeminiRejectsDuplicateCandidatesAndIncompleteResponse(t *testing.T) {
	for _, native := range []string{
		`{"candidates":[{"index":0,"content":{"parts":[{"text":"first"}]},"finishReason":"STOP"},{"index":0,"content":{"parts":[{"text":"duplicate"}]},"finishReason":"STOP"}]}`,
		`{"candidates":[{"index":-1,"content":{"parts":[{"text":"bad index"}]},"finishReason":"STOP"}]}`,
		`{"candidates":[{"content":{"parts":[{"text":"truncated before finish"}]}}]}`,
	} {
		if _, _, _, err := NewGeminiAdapter().DecodeChatResponse(Route{}, ChatRequest{}, []byte(native)); err == nil {
			t.Fatalf("invalid nonstream candidates accepted: %s", native)
		}
	}
	decoder := geminiTestStream(`{"candidates":[{"index":0,"content":{"parts":[{"text":"first"}]}},{"index":0,"content":{"parts":[{"text":"duplicate"}]}}]}`)
	if _, _, _, _, _, err := decoder.Next(); err == nil {
		t.Fatal("duplicate indexes in one stream event accepted")
	}
	for _, raw := range []string{`{}`, `{"text":null}`, `{"thoughtSignature":null}`, `{"thought":false}`, `{"unknown":"field"}`, `{"text":"answer","inlineData":{"mimeType":"image/png","data":"x"}}`} {
		if _, _, err := decodeGeminiPart(json.RawMessage(raw)); err == nil {
			t.Fatalf("unsupported output part accepted: %s", raw)
		}
	}
}

func TestMessageMetadataRoundTripPreservesOpaqueNestedExtensions(t *testing.T) {
	raw := []byte(`{"role":"assistant","content":null,"name":"","tool_call_id":"","reasoning_content":"opaque thought","gateway_gemini_parts":{"version":1,"parts":[{"text":"","thoughtSignature":"opaque"}]},"tool_calls":[{"id":"call-a","type":"function","vendor_call":{"n":9007199254740993},"function":{"name":"lookup","arguments":"{}","vendor_function":{"n":1e3}}}]}`)
	var message ChatMessage
	if err := json.Unmarshal(raw, &message); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	if !geminiJSONEqual(raw, encoded) {
		t.Fatalf("metadata or explicit empty fields changed: %s", encoded)
	}
	if !strings.Contains(string(encoded), "9007199254740993") || !strings.Contains(string(encoded), "1e3") {
		t.Fatalf("opaque numeric metadata changed: %s", encoded)
	}
}

func TestMessageMetadataCannotOverrideNormalizedTypedFields(t *testing.T) {
	var message ChatMessage
	if err := json.Unmarshal([]byte(`{"role":"user","content":"original","tool_calls":[]}`), &message); err != nil {
		t.Fatal(err)
	}
	message.Content = "normalized"
	message.Extensions["CoNtEnT"] = json.RawMessage(`"unvalidated"`)
	message.Extensions["ROLE"] = json.RawMessage(`"system"`)
	encoded, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	if string(fields["content"]) != `"normalized"` || string(fields["role"]) != `"user"` || string(fields["tool_calls"]) != `[]` {
		t.Fatalf("typed normalization or explicit empty array lost: %s", encoded)
	}
	if _, exists := fields["CoNtEnT"]; exists {
		t.Fatalf("case-insensitive content alias survived: %s", encoded)
	}
	if _, exists := fields["ROLE"]; exists {
		t.Fatalf("case-insensitive role alias survived: %s", encoded)
	}
}

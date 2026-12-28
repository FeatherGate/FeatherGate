package app

import (
	"encoding/json"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"
)

var (
	_ StreamProgressReporter = (*openAIStreamDecoder)(nil)
	_ StreamProgressReporter = (*anthropicStreamDecoder)(nil)
	_ StreamProgressReporter = (*geminiStreamDecoder)(nil)
)

type progressDecoderOutput struct {
	data  string
	text  string
	usage *Usage
	valid bool
	done  bool
}

func progressSSE(events ...string) string {
	return "data: " + strings.Join(events, "\n\ndata: ") + "\n\n"
}

func progressTestDecoder(adapter Adapter, reader io.Reader) StreamDecoder {
	d := adapter.NewStreamDecoder(Route{}, ChatRequest{Model: "public", Raw: map[string]json.RawMessage{"stream_options": json.RawMessage(`{"include_usage":true}`)}}, reader)
	switch decoder := d.(type) {
	case *anthropicStreamDecoder:
		decoder.created = 123
	case *geminiStreamDecoder:
		decoder.created = 123
	}
	return d
}

func collectProgressOutput(t *testing.T, decoder StreamDecoder) []progressDecoderOutput {
	t.Helper()
	var outputs []progressDecoderOutput
	for i := 0; i < 100; i++ {
		data, text, usage, valid, done, err := decoder.Next()
		if err != nil {
			t.Fatal(err)
		}
		outputs = append(outputs, progressDecoderOutput{string(data), text, usage, valid, done})
		if done {
			return outputs
		}
	}
	t.Fatal("decoder did not terminate")
	return nil
}

func TestBuiltInStreamProgressDoesNotChangeOutput(t *testing.T) {
	for _, tc := range []struct {
		name     string
		adapter  Adapter
		stream   string
		progress int
		arrivals []int
	}{
		{
			name: "openai", adapter: NewOpenAIAdapter(), progress: 8,
			arrivals: []int{0, 1, 2, 3, 4, 5, 5, 6, 7, 8, 8, 8, 8},
			stream: ": keepalive\n\n" + progressSSE(
				`{"choices":[{"delta":{"role":"assistant"}}]}`,
				`{"choices":[{"delta":{"content":"hello"}}]}`,
				`{"choices":[{"delta":{"refusal":"cannot"}}]}`,
				`{"choices":[{"delta":{"reasoning":"one"}}]}`,
				`{"choices":[{"delta":{"reasoning_content":"two"}}]}`,
				`{"choices":[{"delta":{"reasoning_text":"three"}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call"}]}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"read"}}]}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{}"}}]}}]}`,
				`{"choices":[{"delta":{"function_call":{"name":"legacy"}}}]}`,
				`{"choices":[{"delta":{"signature":"opaque"},"finish_reason":"stop"}]}`,
				`{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":2}}`,
				`[DONE]`,
			),
		},
		{
			name: "anthropic", adapter: NewAnthropicAdapter(), progress: 7,
			arrivals: []int{0, 4, 5, 5, 6, 7, 7, 7},
			stream: ": keepalive\n\n" + progressSSE(
				`{"type":"message_start","message":{"id":"message","usage":{"input_tokens":1}}}`,
				`{"type":"ping"}`,
				`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"initial"}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hidden"}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"opaque"}}`,
				`{"type":"content_block_start","index":1,"content_block":{"type":"redacted_thinking","data":"opaque-content"}}`,
				`{"type":"content_block_start","index":2,"content_block":{"type":"text","text":"hello"}}`,
				`{"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":" world"}}`,
				`{"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":""}}`,
				`{"type":"content_block_start","index":3,"content_block":{"type":"tool_use","id":"call","name":"read","input":{}}}`,
				`{"type":"content_block_delta","index":3,"delta":{"type":"input_json_delta","partial_json":"{}"}}`,
				`{"type":"content_block_stop","index":3}`,
				`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":2}}`,
				`{"type":"message_stop"}`,
			),
		},
		{
			name: "gemini", adapter: NewGeminiAdapter(), progress: 3,
			arrivals: []int{0, 1, 1, 2, 3, 3, 3, 3},
			stream: ": keepalive\n\n" + progressSSE(
				`{"candidates":[{"content":{"parts":[]}}]}`,
				`{"candidates":[{"content":{"parts":[{"thought":true,"text":"hidden"}]}}]}`,
				`{"candidates":[{"content":{"parts":[{"thoughtSignature":"opaque"}]}}]}`,
				`{"candidates":[{"content":{"parts":[{"text":"hello"}]}}]}`,
				`{"candidates":[{"content":{"parts":[{"functionCall":{"id":"call","name":"read","args":{}}}]}}]}`,
				`{"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":2}}`,
				`{"candidates":[{"finishReason":"STOP"}]}`,
			),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			baseline := collectProgressOutput(t, progressTestDecoder(tc.adapter, strings.NewReader(tc.stream)))
			decoder := progressTestDecoder(tc.adapter, strings.NewReader(tc.stream))
			progress := 0
			decoder.(StreamProgressReporter).SetProgressCallback(func() { progress++ })
			var observed []progressDecoderOutput
			for i, want := range tc.arrivals {
				data, text, usage, valid, done, err := decoder.Next()
				if err != nil {
					t.Fatal(err)
				}
				observed = append(observed, progressDecoderOutput{string(data), text, usage, valid, done})
				if progress != want || done != (i == len(tc.arrivals)-1) {
					t.Fatalf("Next %d: progress=%d, want %d; done=%v", i, progress, want, done)
				}
			}
			if progress != tc.progress {
				t.Fatalf("progress callbacks=%d, want %d", progress, tc.progress)
			}
			if !reflect.DeepEqual(observed, baseline) {
				t.Fatalf("callback changed wire output or usage:\nwith=%+v\nwithout=%+v", observed, baseline)
			}
		})
	}
}

func TestAnthropicHiddenProgressWhileNextWaitsForVisibleOutput(t *testing.T) {
	reader, writer := io.Pipe()
	t.Cleanup(func() { reader.Close(); writer.Close() })
	decoder := progressTestDecoder(NewAnthropicAdapter(), reader)
	progress := make(chan struct{}, 4)
	decoder.(StreamProgressReporter).SetProgressCallback(func() { progress <- struct{}{} })
	result := make(chan progressDecoderOutput, 1)
	failure := make(chan error, 1)
	go func() {
		data, text, usage, valid, done, err := decoder.Next()
		if err != nil {
			failure <- err
			return
		}
		result <- progressDecoderOutput{string(data), text, usage, valid, done}
	}()
	if _, err := io.WriteString(writer, ": keepalive\n\n"+progressSSE(
		`{"type":"ping"}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"opaque"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hidden"}}`,
	)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-progress:
	case err := <-failure:
		t.Fatal(err)
	case <-time.After(3 * time.Second):
		t.Fatal("hidden model progress was not reported")
	}
	select {
	case <-progress:
		t.Fatal("ping, empty thinking, or signature counted as progress")
	case output := <-result:
		t.Fatalf("hidden reasoning escaped Next: %+v", output)
	default:
	}
	if _, err := io.WriteString(writer, progressSSE(`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":"visible"}}`)); err != nil {
		t.Fatal(err)
	}
	select {
	case output := <-result:
		want := string(openAIChunk("", 123, "public", map[string]any{"content": "visible"}, nil, nil))
		if output.data != want || output.text != "visible" || !output.valid || output.done || output.usage != nil {
			t.Fatalf("unexpected visible output: %+v", output)
		}
	case err := <-failure:
		t.Fatal(err)
	case <-time.After(3 * time.Second):
		t.Fatal("Next did not return visible output")
	}
}

func TestMalformedStreamEventsDoNotReportProgress(t *testing.T) {
	for _, tc := range []struct {
		name    string
		adapter Adapter
		event   string
	}{
		{"openai_invalid_choice", NewOpenAIAdapter(), `{"choices":[{"delta":{"content":"text"}},false]}`},
		{"openai_error", NewOpenAIAdapter(), `{"error":{"message":"failed"},"choices":[{"delta":{"content":"text"}}]}`},
		{"anthropic_invalid_thinking", NewAnthropicAdapter(), `{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":123}}`},
		{"anthropic_invalid_tool", NewAnthropicAdapter(), `{"type":"content_block_start","content_block":{"type":"tool_use","id":"call","name":""}}`},
		{"gemini_invalid_part_after_thought", NewGeminiAdapter(), `{"candidates":[{"content":{"parts":[{"thought":true,"text":"hidden"},{"unsupported":"value"}]}}]}`},
		{"gemini_invalid_candidate_after_text", NewGeminiAdapter(), `{"candidates":[{"index":0,"content":{"parts":[{"text":"text"}]}},{"index":0}]}`},
		{"gemini_invalid_function_args", NewGeminiAdapter(), `{"candidates":[{"content":{"parts":[{"functionCall":{"name":"read","args":"invalid"}}]}}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decoder := progressTestDecoder(tc.adapter, strings.NewReader(progressSSE(tc.event)))
			progress := 0
			decoder.(StreamProgressReporter).SetProgressCallback(func() { progress++ })
			_, _, _, _, _, err := decoder.Next()
			if err == nil || progress != 0 {
				t.Fatalf("err=%v progress=%d, want error without progress", err, progress)
			}
		})
	}
}

func TestAnthropicThinkingProgressRequiresActiveThinkingBlock(t *testing.T) {
	for _, tc := range []struct {
		name   string
		events []string
	}{
		{
			name: "orphan",
			events: []string{
				`{"type":"content_block_delta","index":999,"delta":{"type":"thinking_delta","thinking":"hidden"}}`,
			},
		},
		{
			name: "text_block",
			events: []string{
				`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hidden"}}`,
			},
		},
		{
			name: "redacted_block",
			events: []string{
				`{"type":"content_block_start","index":0,"content_block":{"type":"redacted_thinking","data":""}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hidden"}}`,
			},
		},
		{
			name: "stopped_thinking_block",
			events: []string{
				`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
				`{"type":"content_block_stop","index":0}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hidden"}}`,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := progressSSE(append(tc.events, `{"type":"message_stop"}`)...)
			decoder := progressTestDecoder(NewAnthropicAdapter(), strings.NewReader(stream))
			progress := 0
			decoder.(StreamProgressReporter).SetProgressCallback(func() { progress++ })
			data, text, usage, valid, done, err := decoder.Next()
			if err != nil || progress != 0 || len(data) != 0 || text != "" || usage != nil || valid || !done {
				t.Fatalf("ignored thinking changed decoder behavior: progress=%d data=%s text=%q usage=%+v valid=%v done=%v err=%v", progress, data, text, usage, valid, done, err)
			}
		})
	}
}

package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The reference is the exact chunk returned by Next, after model rewriting
// and usage filtering. The watchdog sees canonical choices only, while the
// historical timing decoder also accepts case-folded top-level aliases.
func checkStreamEventSignals(t *testing.T, name string, event firstStreamEvent, alias bool) {
	t.Helper()
	if len(event.data) > 0 && event.signals.known == alias {
		t.Fatalf("%s: known=%v alias=%v", name, event.signals.known, alias)
	}
	if len(event.data) == 0 && (event.signals.progress || event.signals.reasoning || event.signals.visible) {
		t.Fatalf("%s retained previous signals: %+v", name, event.signals)
	}
	p, r, v := streamEventSignals(event.data)
	got := event.outputSignals()
	if !got.known || got.progress != p || got.reasoning != r || got.visible != v {
		t.Fatalf("%s: observed %+v, wire progress/reasoning/visible = %t/%t/%t", name, got, p, r, v)
	}
}

func TestOpenAIStreamSignalWireParity(t *testing.T) {
	// Pin the expected result independently of inspectStreamPart, which is
	// shared by the optimized path and the wire decoder used for comparison.
	none := streamTimingSignals{known: true}
	visible := streamTimingSignals{known: true, progress: true, visible: true}
	reasoning := streamTimingSignals{known: true, progress: true, reasoning: true}
	mixed := streamTimingSignals{known: true, progress: true, reasoning: true, visible: true}
	tool := streamTimingSignals{known: true, progress: true}
	fallback := streamTimingSignals{}
	frames := []struct {
		name, wire string
		want       streamTimingSignals
		watchdog   bool
	}{
		{"text", idleTextChunk, visible, true},
		{"role", idleRoleChunk, none, false},
		{"empty", `{"choices":[{"delta":{"content":""}}]}`, none, false},
		{"annotation", `{"choices":[{"delta":{"content":[{"type":"annotation","text":"label"}]}}]}`, none, false},
		{"signed", `{"choices":[{"delta":{"thought_signature":"proof","reasoning_details":[{"signature":"opaque"}]}}]}`, none, false},
		{"large-number", `{"choices":[{"delta":{"content":[{"type":"output_text","text":" <&> ","offset":1e999999}],"reasoning":{"label":9007199254740993123}}}]}`, visible, true},
		{"reasoning", `{"choices":[{"delta":{"reasoning_content":"plan","reasoning_text":1e9999}}]}`, reasoning, true},
		{"nested-summary", `{"choices":[{"message":{"reasoning":{"summary":[{"text":"why"}]}}}]}`, reasoning, true},
		{"mixed-choices", `{"choices":[{"index":0,"message":{"content":"one"}},{"index":1,"delta":{"content":[{"type":"reasoning_text","text":"two"}]}}]}`, mixed, true},
		{"mixed-parts", `{"choices":[{"message":{"reasoning_text":"why"},"delta":{"refusal":{"refusal":"no"}}}]}`, mixed, true},
		{"refusal", `{"choices":[{"delta":{"content":{"type":"refusal","refusal":"blocked"}}}]}`, visible, true},
		{"audio", `{"choices":[{"delta":{"audio":{"id":"id","data":"QQ=="}}}]}`, none, false},
		{"image", `{"choices":[{"delta":{"images":[{"image_url":{"url":"data:image/png;base64,AA=="}}]}}]}`, none, false},
		{"tool-id", `{"choices":[{"delta":{"tool_calls":[{"id":9007199254740993,"function":{"arguments":""}}]}}]}`, none, false},
		{"tool", `{"choices":[{"delta":{"tool_calls":[false,{"function":{"arguments":{"x":1e999999}}}]}}]}`, tool, true},
		{"legacy-tool", `{"choices":[{"delta":{"function_call":{"name":"lookup"}}}]}`, tool, true},
		{"nested-alias", `{"choice\u0073":[{"DELTA":{"CoNtEnT":"yes","TOOL_CALLS":false}}]}`, visible, true},
		{"duplicate", `{"choices":[{"delta":{"content":"ignore"}}],"choices":[{"delta":{"role":"assistant"}}]}`, none, false},
		{"alias-only", `{"Choices":[{"delta":{"content":"client-only"}}]}`, fallback, false},
		{"alias-and-canonical", `{"Choices":[{"message":{"content":"alias"}}],"choices":[{"delta":{"role":"assistant"}}]}`, fallback, false},
		{"unicode-alias", `{"choices":[{"delta":{"content":"route-only"}}],"choiceſ":[]}`, fallback, true},
		{"invalid-alias", `{"CHOICES":{},"choices":[{"delta":{"reasoning":"plan"}}]}`, fallback, true},
		{"usage", openAIContractUsage, none, false},
		{"finish", idleFinishChunk, none, false},
	}
	var wire []string
	for _, f := range frames {
		wire = append(wire, f.wire)
	}
	route := diagnosticRoute("http://127.0.0.1:1/v1")
	decoder := NewOpenAIAdapter().NewStreamDecoder(route, ChatRequest{Model: "client", Stream: true}, strings.NewReader(diagnosticSSE(append(wire, "[DONE]")...))).(*openAIStreamDecoder)
	progress := 0
	decoder.SetProgressCallback(func() { progress++ })
	var pending []firstStreamEvent
	for _, f := range frames {
		before := progress
		data, _, _, valid, done, err := decoder.Next()
		if err != nil || !valid || done || len(data) == 0 || progress-before != boolInt(f.watchdog) {
			t.Fatalf("%s: valid=%t done=%t size=%d progress=%d err=%v", f.name, valid, done, len(data), progress-before, err)
		}
		if f.want.known && decoder.last != f.want {
			t.Fatalf("%s: cached %+v, expected %+v", f.name, decoder.last, f.want)
		}
		pending = append(pending, firstStreamEvent{data: data, signals: decoder.last})
	}
	data, _, _, _, done, err := decoder.Next()
	if err != nil || !done || len(data) != 0 {
		t.Fatalf("terminal: done=%t err=%v", done, err)
	}
	checkStreamEventSignals(t, "terminal", firstStreamEvent{data: data, signals: decoder.last}, false)
	// Consume only after the decoder has advanced through every event and DONE.
	for i, event := range pending {
		checkStreamEventSignals(t, frames[i].name, event, !frames[i].want.known)
	}
}

func TestOpenAIStreamSignalSkippedAndDeferred(t *testing.T) {
	const signed = `{"choices":[{"index":0,"delta":{"thought_signature":"carry"}}]}`
	for _, requested := range []bool{false, true} {
		req := ChatRequest{Model: "client", Stream: true}
		if requested {
			req.Raw = map[string]json.RawMessage{"stream_options": json.RawMessage(`{"include_usage":true}`)}
		}
		events := []string{`{"Choices":[{"delta":{"content":"not-routed"}}]}`, openAIContractUsage, signed, idleTextChunk}
		if !requested {
			events = append(events, openAIContractUsage)
		}
		events = append(events, "[DONE]")
		// In-memory decoder only. The official profile hides injected usage.
		decoder := NewOpenAIAdapter().NewStreamDecoder(diagnosticRoute("https://api.openai.com/v1"), req, strings.NewReader(diagnosticSSE(events...))).(*openAIStreamDecoder)
		for i := range events {
			data, _, _, valid, done, err := decoder.Next()
			emitted := i == 2 || i == 3 || requested && i == len(events)-1
			if err != nil || done != (i == len(events)-1) || (len(data) > 0) != emitted || valid != (i >= 2 && !done) {
				t.Fatalf("requested=%t event=%d bytes=%d valid=%t done=%t err=%v", requested, i, len(data), valid, done, err)
			}
			checkStreamEventSignals(t, events[i], firstStreamEvent{data: data, signals: decoder.last}, false)
		}
	}
}

func TestOpenAIStreamSignalClearedOnError(t *testing.T) {
	empty := firstStreamEvent{signals: streamTimingSignals{known: true, progress: true, reasoning: true, visible: true}}
	if got := empty.outputSignals(); got != (streamTimingSignals{known: true}) {
		t.Fatalf("empty payload inherited output: %+v", got)
	}
	for _, bad := range []string{"{", `{"choices":null}`, `{"choices":[{"delta":{"content":"discard"}},false]}`, `{"error":{"message":"stop"}}`} {
		decoder := NewOpenAIAdapter().NewStreamDecoder(Route{}, ChatRequest{Stream: true}, strings.NewReader(diagnosticSSE(idleTextChunk, bad))).(*openAIStreamDecoder)
		if _, _, _, _, _, err := decoder.Next(); err != nil {
			t.Fatal(err)
		}
		data, _, _, valid, done, err := decoder.Next()
		if err == nil || valid || done || len(data) != 0 {
			t.Fatalf("bad event accepted: %s", bad)
		}
		checkStreamEventSignals(t, bad, firstStreamEvent{data: data, signals: decoder.last}, false)
	}
}

func TestOpenAIStreamSignalAliasDelivery(t *testing.T) {
	// After the route has been selected by a tool, the extension-only
	// event is forwarded verbatim. Historically timing recognizes its
	// case-folded name even though route selection and text logging do not.
	const alias = `{"Choices":[{"message":{"content":"visible","reasoning":"plan"}}]}`
	app := testServer(t, testStore(t))
	t.Cleanup(app.CloseUpstreams)
	nativeHandlerTransport(app, func(r *http.Request) (*http.Response, error) {
		return nativeResponsesTestResponse(diagnosticSSE(idleToolChunk, alias, idleFinishChunk, "[DONE]"), true), nil
	})
	var delivery streamDeliveryTiming
	w := httptest.NewRecorder()
	routes := []Route{diagnosticRoute("http://127.0.0.1:1/v1")}
	_, _, text, _, attempts, err := app.gateway.executeStream(t.Context(), w, idleTestRequest(t), routes, &delivery, keepAllText)
	if err != nil || len(attempts) != 1 || text != "" || delivery.firstVisibleText.IsZero() || !strings.Contains(w.Body.String(), `"Choices"`) {
		t.Fatalf("alias delivery: attempts=%d text=%q timing=%+v err=%v", len(attempts), text, delivery, err)
	}
	ev := attempts[0].Diagnostics.Stream
	if ev == nil || ev.ProgressEvents != 1 || ev.OutputEvents != 2 || !ev.ReasoningObserved {
		t.Fatalf("route progress and timing were conflated: %+v", ev)
	}
}

func TestOpenAIStreamSignalBufferedDelivery(t *testing.T) {
	const content = `{"choices":[{"index":0,"delta":{"content":"visible","reasoning_content":"plan"},"finish_reason":"stop"}]}`
	app := testServer(t, testStore(t))
	t.Cleanup(app.CloseUpstreams)
	calls := 0
	nativeHandlerTransport(app, func(r *http.Request) (*http.Response, error) {
		calls++
		return nativeResponsesTestResponse(diagnosticSSE(idleRoleChunk, content, "[DONE]"), true), nil
	})
	routes := []Route{diagnosticRoute("http://127.0.0.1:1/v1"), diagnosticRoute("http://127.0.0.1:1/backup/v1")}
	routes[0].ID, routes[1].ID = 1, 2
	var delivery streamDeliveryTiming
	w := &failSecondOpenAIFlush{ResponseRecorder: httptest.NewRecorder()}
	_, _, _, ttft, attempts, err := app.gateway.executeStream(t.Context(), w, idleTestRequest(t), routes, &delivery, keepAllText)
	if err == nil || calls != 1 || w.flushes != 2 || len(attempts) != 1 || ttft == nil || !delivery.firstVisibleText.IsZero() {
		t.Fatalf("buffered role borrowed the later text: calls=%d flushes=%d ttft=%v delivery=%+v err=%v", calls, w.flushes, ttft, delivery, err)
	}
	ev := attempts[0].Diagnostics.Stream
	if ev == nil || ev.OutputEvents != 1 || !ev.ReasoningObserved || ev.CompletionForwarded {
		t.Fatalf("incorrect received/forwarded evidence: %+v", ev)
	}
}

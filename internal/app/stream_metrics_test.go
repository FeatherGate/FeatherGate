package app

import (
	"testing"
	"time"
)

func TestSyntheticDeliveryNeverGetsTPSEvenWithNativeLookingTiming(t *testing.T) {
	for _, markerOnly := range []bool{false, true} {
		t.Run(stringJSON(markerOnly), func(t *testing.T) {
			first, last, tokens := int64(100), int64(500), int64(40)
			e := &StreamEvidence{DeliveryMode: "nonstream_synthesized", TimingVersion: 1, ExpectedChoices: 2, OutputEvents: 4, OutputFirstMS: &first, OutputLastMS: &last, AllChoicesFinished: true, CompletionForwarded: true}
			a := AttemptLog{Status: "success", Diagnostics: &AttemptDiagnostics{Stream: e}}
			if markerOnly {
				e.DeliveryMode = ""
				a.ParameterChanges = []string{multimodalStreamFallbackChange}
			}
			attempts := []AttemptLog{{Status: "failed", Diagnostics: &AttemptDiagnostics{Stream: &StreamEvidence{DeliveryMode: "native_stream", TimingVersion: 1}}}, a}
			record := RequestRecord{TPS: new(float64), TPSQuality: "approximate"}
			applyStreamingMetrics(&record, Usage{OutputTokens: &tokens, Quality: "real"}, attempts, true)
			if record.TPS != nil || record.TPSQuality != "unknown" {
				t.Fatalf("synthetic multi-choice timing produced TPS=%v quality=%s", record.TPS, record.TPSQuality)
			}
			item := map[string]any{"tps": 100.0, "tps_quality": "approximate", "ttft_ms": int64(9000)}
			projectStoredStreamMetrics(item, attempts)
			if _, exists := item["tps"]; exists || item["delivery_mode"] != "nonstream_synthesized" || item["tps_basis"] != "unknown" || item["tps_quality"] != "unknown" || item["ttft_ms"] != int64(9000) {
				t.Fatalf("synthetic mode projection: %#v", item)
			}
		})
	}
}

func TestMeaningfulStreamOutputExcludesProtocolOnlyEvents(t *testing.T) {
	for _, tc := range []struct {
		name, data        string
		output, reasoning bool
	}{
		{"role", `{"choices":[{"delta":{"role":"assistant","content":""}}]}`, false, false},
		{"usage", `{"choices":[],"usage":{"completion_tokens":10}}`, false, false},
		{"finish", `{"choices":[{"delta":{},"finish_reason":"stop"}]}`, false, false},
		{"tool metadata", `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call","type":"function","function":{"arguments":""}}]}}]}`, false, false},
		{"signature", `{"choices":[{"delta":{"gateway_gemini_parts":{"parts":[{"thoughtSignature":"opaque"}]}}}]}`, false, false},
		{"text", `{"choices":[{"delta":{"content":"hello"}}]}`, true, false},
		{"whitespace token", `{"choices":[{"delta":{"content":" "}}]}`, true, false},
		{"reasoning", `{"choices":[{"delta":{"reasoning_content":"plan"}}]}`, true, true},
		{"tool name", `{"choices":[{"delta":{"tool_calls":[{"function":{"name":"lookup"}}]}}]}`, true, false},
		{"tool arguments", `{"choices":[{"delta":{"tool_calls":[{"function":{"arguments":"{}"}}]}}]}`, true, false},
		{"legacy tool arguments", `{"choices":[{"delta":{"function_call":{"arguments":"{}"}}}]}`, true, false},
		{"content parts", `{"choices":[{"delta":{"content":[{"type":"text","text":"hello"}]}}]}`, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output, reasoning := meaningfulStreamOutput([]byte(tc.data))
			if output != tc.output || reasoning != tc.reasoning {
				t.Fatalf("output=%v reasoning=%v, want %v %v", output, reasoning, tc.output, tc.reasoning)
			}
		})
	}
}

func TestStreamTimingStopsAtLastMeaningfulOutput(t *testing.T) {
	started := time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC)
	var timing streamOutputTiming
	timing.headers = started.Add(20 * time.Millisecond)
	timing.firstEvent = started.Add(30 * time.Millisecond)
	timing.observeSignals(firstStreamEvent{data: []byte(`{"choices":[{"delta":{"role":"assistant"}}]}`)}.outputSignals(), timing.firstEvent)
	timing.observeSignals(firstStreamEvent{data: []byte(`{"choices":[],"usage":{"completion_tokens":2}}`)}.outputSignals(), started.Add(40*time.Millisecond))
	if timing.ttft(started) != nil {
		t.Fatal("role/usage established a TTFT")
	}
	timing.observeSignals(firstStreamEvent{data: []byte(`{"choices":[{"delta":{"content":"a"}}]}`)}.outputSignals(), started.Add(300*time.Millisecond))
	timing.observeSignals(firstStreamEvent{data: []byte(`{"choices":[{"delta":{"content":"b"}}]}`)}.outputSignals(), started.Add(500*time.Millisecond))
	timing.observeSignals(firstStreamEvent{data: []byte(`{"choices":[{"delta":{},"finish_reason":"stop"}]}`)}.outputSignals(), started.Add(900*time.Millisecond))
	attempt := AttemptLog{Status: "success"}
	timing.save(&attempt, started)
	e := attempt.Diagnostics.Stream
	if *attempt.TTFTMS != 300 || *e.OutputFirstMS != 300 || *e.OutputLastMS != 500 || e.OutputEvents != 2 || *e.HeadersMS != 20 || *e.FirstEventMS != 30 {
		t.Fatalf("unexpected timing: %+v", e)
	}
	output := int64(10)
	record := RequestRecord{DurationMS: 9000}
	applyStreamingMetrics(&record, Usage{OutputTokens: &output, Quality: "real"}, []AttemptLog{attempt}, true)
	if record.TPS == nil || *record.TPS != 50 || record.TPSQuality != "approximate" {
		t.Fatalf("log tail affected metrics: %+v", record)
	}
}

func TestStreamingMetricsRequireObservableCompleteOutput(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		events                      int
		interval                    int64
		complete, reasoningObserved bool
		reasoning                   int64
		quality, wantQuality        string
	}{
		{"single burst", 1, 1000, true, false, 0, "real", "unknown"},
		{"same timestamp", 2, 0, true, false, 0, "real", "unknown"},
		{"tiny interval", 2, 2, true, false, 0, "real", "unknown"},
		{"partial cancelled", 2, 200, false, false, 0, "real", "unknown"},
		{"hidden reasoning", 2, 200, true, false, 5, "real", "unknown"},
		{"observed reasoning", 2, 200, true, true, 5, "real", "approximate"},
		{"estimated tokens", 2, 200, true, false, 0, "estimated", "estimated"},
		{"unknown usage", 2, 200, true, false, 0, "unknown", "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, last, tokens := int64(200), int64(200)+tc.interval, int64(10)
			attempt := AttemptLog{Status: "success", Diagnostics: &AttemptDiagnostics{Stream: &StreamEvidence{TimingVersion: 1, OutputEvents: tc.events, OutputFirstMS: &first, OutputLastMS: &last, ReasoningObserved: tc.reasoningObserved}}}
			stale := 1000000.0
			record := RequestRecord{TPS: &stale, TPSQuality: "real"}
			applyStreamingMetrics(&record, Usage{OutputTokens: &tokens, ReasoningTokens: &tc.reasoning, Quality: tc.quality}, []AttemptLog{attempt}, tc.complete)
			if record.TPSQuality != tc.wantQuality || (record.TPS == nil) != (tc.wantQuality == "unknown") {
				t.Fatalf("TPS=%v quality=%s", record.TPS, record.TPSQuality)
			}
		})
	}
}

func TestNativeAnthropicStreamingTPSIsUnknownWithoutThinkingTimeline(t *testing.T) {
	first, last, tokens := int64(100), int64(1100), int64(50)
	attempt := AttemptLog{Status: "success", Diagnostics: &AttemptDiagnostics{Stream: &StreamEvidence{
		TimingVersion: 1, OutputEvents: 10, OutputFirstMS: &first, OutputLastMS: &last,
	}}}
	stale := 999999.0
	record := RequestRecord{ActualRoute: &Route{ProviderProtocol: ProtocolAnthropic}, TPS: &stale, TPSQuality: "real"}
	applyStreamingMetrics(&record, Usage{OutputTokens: &tokens, Quality: "real"}, []AttemptLog{attempt}, true)
	if record.TPS != nil || record.TPSQuality != "unknown" {
		t.Fatalf("native Anthropic TPS=%v quality=%s without a thinking timeline", record.TPS, record.TPSQuality)
	}
}

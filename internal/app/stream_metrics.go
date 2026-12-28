package app

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"
)

// Streaming timing describes gateway receipt of meaningful output. It cannot
// establish provider token generation time: providers may buffer several tokens
// per event, and output token usage includes the first observed burst.
type streamOutputTiming struct {
	first, last         time.Time
	headers, firstEvent time.Time
	events              int
	reasoning           bool
}

// Scalar evidence travels with a frame even if the decoder reads ahead.
type streamTimingSignals struct {
	known, progress, reasoning, visible bool
}

func (e firstStreamEvent) outputSignals() streamTimingSignals {
	if len(e.data) == 0 {
		return streamTimingSignals{known: true}
	}
	if e.signals.known {
		return e.signals
	}
	progress, reasoning, visible := streamEventSignals(e.data)
	return streamTimingSignals{known: true, progress: progress, reasoning: reasoning, visible: visible}
}

func (t *streamOutputTiming) observeSignals(signals streamTimingSignals, received time.Time) {
	if !signals.progress {
		return
	}
	if t.first.IsZero() {
		t.first = received
	}
	t.last = received
	t.events++
	t.reasoning = t.reasoning || signals.reasoning
}

func (t *streamOutputTiming) ttft(started time.Time) *int64 {
	if t.first.IsZero() {
		return nil
	}
	v := max(int64(0), t.first.Sub(started).Milliseconds())
	return &v
}

func (t *streamOutputTiming) save(attempt *AttemptLog, started time.Time) {
	d := ensureDiagnostics(attempt)
	if d.Stream == nil {
		d.Stream = &StreamEvidence{}
	}
	d.Stream.TimingVersion = 1
	d.Stream.DeliveryMode = "native_stream"
	if !t.headers.IsZero() {
		v := max(int64(0), t.headers.Sub(started).Milliseconds())
		d.Stream.HeadersMS = &v
	}
	if !t.firstEvent.IsZero() {
		v := max(int64(0), t.firstEvent.Sub(started).Milliseconds())
		d.Stream.FirstEventMS = &v
	}
	d.Stream.OutputFirstMS = t.ttft(started)
	if !t.last.IsZero() {
		v := max(int64(0), t.last.Sub(started).Milliseconds())
		d.Stream.OutputLastMS = &v
	}
	d.Stream.OutputEvents = t.events
	d.Stream.ReasoningObserved = t.reasoning
	attempt.TTFTMS = t.ttft(started)
}

// Only the enclosing choice must be an object. Decode the optional payload
// fields independently from provider-specific annotations. A non-standard
// sibling must not hide a real token, tool call or refusal in the same event.
type streamPart struct {
	Role, Content, Refusal, Reasoning, Audio, Images any
	ReasoningContent                                 any             `json:"reasoning_content"`
	ReasoningText                                    any             `json:"reasoning_text"`
	FunctionCall                                     json.RawMessage `json:"function_call"`
	ToolCalls                                        json.RawMessage `json:"tool_calls"`
}

type streamSignals struct {
	text                                    string
	visible, reasoning, tool, media, header bool
}

func (s streamSignals) progress() bool { return s.visible || s.reasoning || s.tool }
func (s streamSignals) output() bool   { return s.progress() || s.media }

// Media identifiers, format declarations and expiry times alone carry
// no generated media. Follow the payload fields, including nested URLs.
func streamMediaPayload(v any) bool {
	switch value := v.(type) {
	case string:
		return value != ""
	case []any:
		for _, item := range value {
			if streamMediaPayload(item) {
				return true
			}
		}
	case map[string]any:
		for _, key := range []string{"url", "data", "b64_json", "transcript", "image_url", "image", "audio", "input_audio", "output_audio", "source"} {
			if streamMediaPayload(value[key]) {
				return true
			}
		}
	}
	return false
}

func streamFunctionOutput(raw json.RawMessage) bool {
	if len(raw) == 0 || raw[0] != '{' {
		return false
	}
	var f struct{ Name, Arguments json.RawMessage }
	if json.Unmarshal(raw, &f) != nil {
		return false
	}
	return (openAIFunctionDelta{Name: rawJSONString(f.Name), Arguments: f.Arguments}).hasOutput()
}

func inspectStreamPart(raw json.RawMessage) streamSignals {
	var s streamSignals
	if len(raw) == 0 || raw[0] != '{' {
		return s
	}
	var part streamPart
	// A digit-free JSON object cannot contain a number. Decode its existing
	// bytes directly without another growing buffer. A digit anywhere (even
	// inside a string) selects the original lossless path. This avoids both
	// rounding and an expensive second parse for out-of-range numbers.
	if bytes.ContainsAny(raw, "0123456789") || json.Unmarshal(raw, &part) != nil {
		part = streamPart{}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if decoder.Decode(&part) != nil {
			return s
		}
	}
	role, _ := part.Role.(string)
	audio, _ := part.Audio.(map[string]any)
	audioID, _ := audio["id"].(string)
	s.header = role != "" || audioID != ""
	s.media = streamMediaPayload(part.Images) || streamMediaPayload(part.Audio)
	s.text, _ = part.Content.(string)
	parts, _ := part.Content.([]any)
	if block, ok := part.Content.(map[string]any); ok {
		parts = []any{block}
	}
	if len(parts) > 0 {
		var text strings.Builder
		for _, item := range parts {
			block, _ := item.(map[string]any)
			value, _ := block["text"].(string)
			kind, _ := block["type"].(string)
			switch strings.ToLower(strings.TrimSpace(kind)) {
			case "text", "input_text", "output_text":
				text.WriteString(value)
			case "refusal":
				s.visible = s.visible || streamFieldHasText(block)
			case "reasoning_text":
				s.reasoning = s.reasoning || value != ""
			case "image_url", "input_image", "output_image", "input_audio", "output_audio":
				s.media = s.media || streamMediaPayload(block)
			}
		}
		s.text = text.String()
	}
	s.visible = s.visible || s.text != "" || streamFieldHasText(part.Refusal)
	s.reasoning = s.reasoning || streamFieldHasText(part.ReasoningContent) || streamFieldHasText(part.ReasoningText) || streamFieldHasText(part.Reasoning)
	s.tool = streamFunctionOutput(part.FunctionCall)
	var calls []json.RawMessage
	if len(part.ToolCalls) != 0 && json.Unmarshal(part.ToolCalls, &calls) == nil {
		for _, call := range calls {
			var fields struct{ ID, Function json.RawMessage }
			if json.Unmarshal(call, &fields) == nil {
				s.header = s.header || openAIToolIDPresent(fields.ID)
				s.tool = s.tool || streamFunctionOutput(fields.Function)
			}
		}
	}
	return s
}

// Inspect only text-bearing fields. Labels, annotations, offsets, and
// signature-only parts are never evidence of generated text.
func streamFieldHasText(v any) bool {
	switch value := v.(type) {
	case string:
		return value != ""
	case map[string]any:
		return streamFieldHasText(value["text"]) || streamFieldHasText(value["summary"]) || streamFieldHasText(value["refusal"])
	case []any:
		for _, item := range value {
			if streamFieldHasText(item) {
				return true
			}
		}
	}
	return false
}

type streamChoice struct {
	Message, Delta json.RawMessage
	Finish         json.RawMessage `json:"finish_reason"`
}

// Every adapter sends normalized Chat chunks to timing and delivery. Use
// the same interpretation as routing so optional fields cannot skew TTFT.
func streamEventSignals(data []byte) (progress, reasoning, visible bool) {
	var event struct {
		Choices []streamChoice `json:"choices"`
	}
	if json.Unmarshal(data, &event) != nil {
		return false, false, false
	}
	for _, choice := range event.Choices {
		for _, raw := range []json.RawMessage{choice.Message, choice.Delta} {
			s := inspectStreamPart(raw)
			progress = progress || s.progress()
			reasoning = reasoning || s.reasoning
			visible = visible || s.visible
		}
	}
	return progress, reasoning, visible
}

func meaningfulStreamOutput(data []byte) (bool, bool) {
	progress, reasoning, _ := streamEventSignals(data)
	return progress, reasoning
}

// applyStreamingMetrics needs a complete native stream with multiple observable
// output arrivals. A short/buffered burst has no useful timing resolution; avoid
// turning millisecond rounding or final logging overhead into a TPS spike.
func applyStreamingMetrics(record *RequestRecord, usage Usage, attempts []AttemptLog, complete bool) {
	record.TPS, record.TPSQuality = nil, "unknown"
	if !complete || usage.OutputTokens == nil || *usage.OutputTokens <= 0 || len(attempts) == 0 || streamDeliveryMode(attempts) == "nonstream_synthesized" {
		return
	}
	// The current native Anthropic decoder consumes thinking events without
	// exposing their timing or token split. Its total output cannot be timed
	// against visible text arrivals alone.
	if record.ActualRoute != nil && record.ActualRoute.ProviderProtocol == ProtocolAnthropic {
		return
	}
	a := attempts[len(attempts)-1]
	if a.Status != "success" || a.Diagnostics == nil || a.Diagnostics.Stream == nil {
		return
	}
	e := a.Diagnostics.Stream
	if e.TimingVersion != 1 || e.OutputEvents < 2 || e.OutputFirstMS == nil || e.OutputLastMS == nil {
		return
	}
	interval := *e.OutputLastMS - *e.OutputFirstMS
	if interval < 100 {
		return
	}
	// completion_tokens includes reasoning. Anthropic/Gemini may intentionally
	// omit reasoning deltas; visible text timing cannot measure those tokens.
	if usage.ReasoningTokens != nil && *usage.ReasoningTokens > 0 && !e.ReasoningObserved {
		return
	}
	switch usage.Quality {
	case "real":
		record.TPSQuality = "approximate"
	case "estimated":
		record.TPSQuality = "estimated"
	default:
		return
	}
	v := float64(*usage.OutputTokens) / float64(interval) * 1000
	record.TPS = &v
}

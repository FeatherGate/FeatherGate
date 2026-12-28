package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

func (*OpenAIAdapter) NewStreamDecoder(route Route, in ChatRequest, r io.Reader) StreamDecoder {
	requestedUsage := wantsStreamUsage(in.Raw)
	return &openAIStreamDecoder{sse: NewSSEReader(r), requestModel: in.Model, providerKey: route.ProviderAPIKey, diagnostic: newStreamDiagnosticState(openAIExpectedChoices(in.Raw)),
		requestedUsage: requestedUsage, hideInjectedUsage: isOfficialOpenAIBaseURL(route.ProviderBaseURL) && !requestedUsage}
}

type openAIStreamDecoder struct {
	streamProgressCallback
	last           streamTimingSignals
	sse            *SSEReader
	requestModel   string
	providerKey    string
	diagnostic     streamDiagnosticState
	sawOutput      bool
	sentHeader     bool
	onFinish       func()
	leadingUsage   *Usage
	requestedUsage bool
	deferredUsage  json.RawMessage
	// Set when BuildChatRequest enabled include_usage on the client's behalf.
	hideInjectedUsage bool
}

func (d *openAIStreamDecoder) StreamEvidence() StreamEvidence { return d.diagnostic.snapshot() }
func (d *openAIStreamDecoder) setFinishCallback(f func())     { d.onFinish = f }

// Stream events are open-ended. Only their outer structure is mandatory.
// Inspect known output fields to select a route and to track completion,
// but forward the original event, including extensions, once output starts.
type openAIStreamFrame struct {
	observed                     []json.RawMessage
	choiceCount                  int
	text                         string
	output                       bool
	finish                       bool
	header                       bool
	progress, reasoning, visible bool
}

// Before the first result, keep non-empty delta fields in wire order.
// Providers can require unknown extensions for replaying later tool calls.
// Inspect only the outer value: zero, false and populated containers count.
func openAIDeltaHasData(raw json.RawMessage) bool {
	if len(raw) == 0 || raw[0] != '{' {
		return false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}
	for _, v := range fields {
		if string(v) == "null" || string(v) == `""` {
			continue
		}
		if (v[0] == '[' || v[0] == '{') && len(bytes.TrimSpace(v[1:len(v)-1])) == 0 {
			continue
		}
		return true
	}
	return false
}

func readOpenAIStreamFrame(raw json.RawMessage) (openAIStreamFrame, error) {
	var frame openAIStreamFrame
	if len(raw) == 0 {
		return frame, nil // e.g. a standalone usage or provider metadata event
	}
	var choices []json.RawMessage
	if json.Unmarshal(raw, &choices) != nil || choices == nil {
		return frame, protocolError("upstream_invalid_response", "openai choices must be an array")
	}
	frame.choiceCount = len(choices)
	frame.observed = choices[:0]
	var texts []string
	for _, choice := range choices {
		var item streamChoice
		if choice[0] != '{' || json.Unmarshal(choice, &item) != nil {
			return openAIStreamFrame{}, protocolError("upstream_invalid_response", "openai choice must be an object")
		}
		output := false
		for _, rawPart := range []json.RawMessage{item.Message, item.Delta} {
			if len(rawPart) == 0 || rawPart[0] != '{' {
				continue
			}
			part := inspectStreamPart(rawPart)
			if part.text != "" {
				texts = append(texts, part.text)
			}
			output = output || part.output()
			frame.header = frame.header || part.header
			frame.progress = frame.progress || part.progress()
			frame.reasoning = frame.reasoning || part.reasoning
			frame.visible = frame.visible || part.visible
		}
		// All generated tokens may have gone into reasoning. A recognized
		// finish is a result even when the visible answer is empty.
		if normalizeDiagnosticFinish(rawJSONString(item.Finish)) != "unknown" {
			frame.finish = true
			output = true
		}
		if !output && !frame.header && !frame.output {
			frame.header = openAIDeltaHasData(item.Delta)
		}
		frame.output = frame.output || output
		// An annotation after finish is not a new, unfinished choice.
		if output || (hasSemanticValue(item.Finish) && string(item.Finish) != `""`) {
			frame.observed = append(frame.observed, choice)
		}
	}
	frame.text = strings.Join(texts, "")
	return frame, nil
}

// Only hide the usage-only chunk that the gateway requested. A provider
// may include annotations with its counters, even with an empty array.
func openAIUsageOnly(obj map[string]json.RawMessage) bool {
	for key := range obj {
		switch key {
		case "id", "object", "created", "model", "choices", "system_fingerprint", "service_tier", "usage":
		default:
			return false
		}
	}
	return true
}

func (d *openAIStreamDecoder) Next() ([]byte, string, *Usage, bool, bool, error) {
	d.last = streamTimingSignals{known: true}
	event, data, err := d.sse.Next()
	if err != nil {
		if errors.Is(err, io.EOF) {
			err = missingStreamTerminal(ProtocolOpenAI)
		}
		return nil, "", nil, false, false, err
	}
	if event == "error" {
		return nil, "", nil, false, false, newProviderStreamError(ProtocolOpenAI, data, d.providerKey, false)
	}
	if bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]")) {
		d.diagnostic.terminalReceived = true
		if !d.sawOutput && d.sentHeader {
			return nil, "", nil, false, false, protocolError("upstream_incomplete_response", "openai stream contained no output")
		}
		if d.sawOutput && d.deferredUsage != nil {
			out, err := json.Marshal(map[string]any{"model": d.requestModel, "object": "chat.completion.chunk", "choices": []any{}, "usage": d.deferredUsage})
			d.deferredUsage = nil
			return out, "", nil, false, true, err
		}
		return nil, "", nil, false, true, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(data, &obj); err != nil || obj == nil {
		if !json.Valid(data) {
			return nil, "", nil, false, false, protocolError("upstream_invalid_json", "openai stream returned invalid JSON")
		}
		return nil, "", nil, false, false, protocolError("upstream_invalid_response", "openai stream event must be an object")
	}
	if providerErrorEnvelope(obj["error"], obj["type"]) {
		return nil, "", nil, false, false, newProviderStreamError(ProtocolOpenAI, data, d.providerKey, false)
	}
	frame, err := readOpenAIStreamFrame(obj["choices"])
	if err != nil {
		return nil, "", nil, false, false, err
	}
	d.last = streamTimingSignals{known: true, progress: frame.progress, reasoning: frame.reasoning, visible: frame.visible}
	// Routing reads the exact field. Legacy timing uses encoding/json's
	// case-insensitive matching on the rewritten bytes. Reinspect those bytes
	// for aliases, including when both spellings occur in a single event.
	for key := range obj {
		if key != "choices" && strings.EqualFold(key, "choices") {
			d.last.known = false
			break
		}
	}
	if !d.sawOutput && !frame.output && len(frame.observed) != 0 {
		// Unrecognized finish reasons can inform diagnostics but cannot
		// select a route on their own.
		d.diagnostic.uncertain = true
	}
	// Only signal after validating every choice in the event. A bad
	// sibling must not commit a route. Duplicate finishes cannot renew idle.
	if frame.finish && d.onFinish != nil {
		d.onFinish()
		d.onFinish = nil
	}
	d.diagnostic.observeOpenAIChoices(frame.observed)
	u := parseOpenAIUsage(obj["usage"])
	u.ServiceTier = rawJSONString(obj["service_tier"])
	hasUsage := u.InputTokens != nil || u.OutputTokens != nil
	d.diagnostic.observeUsage(u)

	d.sawOutput = d.sawOutput || frame.output
	if !d.sawOutput {
		// Retain only the latest counters. Returning for each event lets
		// the executor check cancellation and its first-progress deadline.
		var usage *Usage
		if hasUsage {
			usage = &u
			d.leadingUsage = usage
			if d.requestedUsage {
				d.deferredUsage = obj["usage"]
			}
		}
		if !frame.header {
			return nil, "", usage, false, false, nil
		}
		// Preserve protocol headers and non-empty extensions in order.
		// They are not output and cannot turn an empty stream into success.
		d.sentHeader = true
		delete(obj, "usage")
		putJSON(obj, "model", d.requestModel)
		out, err := json.Marshal(obj)
		return out, "", usage, true, false, err
	}

	usage := d.leadingUsage
	d.leadingUsage = nil
	if hasUsage {
		d.deferredUsage = nil
		usage = &u
	}
	if d.hideInjectedUsage {
		delete(obj, "usage")
		if hasUsage && frame.choiceCount == 0 && openAIUsageOnly(obj) {
			return nil, "", usage, true, false, nil
		}
	}
	putJSON(obj, "model", d.requestModel)
	out, err := json.Marshal(obj)
	if err != nil {
		return nil, "", nil, false, false, err
	}
	if frame.progress {
		d.reportProgress()
	}
	return out, frame.text, usage, true, false, nil
}

package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const anthropicVersion = "2023-06-01"
const anthropicDefaultMaxTokens int64 = 4096

// A single response can otherwise retain unlimited block indices and IDs,
// even if none of its individual events or argument fragments is large.
const maxAnthropicStreamBlocks = 4096

type AnthropicAdapter struct{}

func NewAnthropicAdapter() Adapter         { return &AnthropicAdapter{} }
func (*AnthropicAdapter) Protocol() string { return ProtocolAnthropic }

func (*AnthropicAdapter) Discover(ctx context.Context, p Provider, client *http.Client) (DiscoveryResult, error) {
	base, err := normalizeBaseURL(p.BaseURL, "https://api.anthropic.com")
	if err != nil {
		return DiscoveryResult{}, err
	}
	var models []DiscoveredModel
	after := ""
	for page := 0; page < 100; page++ {
		u, _ := url.Parse(endpointURL(base, "/v1/models"))
		q := u.Query()
		q.Set("limit", "1000")
		if after != "" {
			q.Set("after_id", after)
		}
		u.RawQuery = q.Encode()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return DiscoveryResult{}, err
		}
		setAnthropicHeaders(req, p.APIKey)
		resp, err := client.Do(req)
		if err != nil {
			return DiscoveryResult{}, errors.New("anthropic model discovery request failed")
		}
		body, readErr := readAdapterBody(resp.Body)
		resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return DiscoveryResult{Models: models, HTTPStatus: resp.StatusCode}, fmt.Errorf("anthropic model discovery returned HTTP %d", resp.StatusCode)
		}
		if readErr != nil {
			return DiscoveryResult{Models: models, HTTPStatus: resp.StatusCode}, readErr
		}
		var payload struct {
			Data    []json.RawMessage `json:"data"`
			HasMore bool              `json:"has_more"`
			LastID  string            `json:"last_id"`
		}
		if json.Unmarshal(body, &payload) != nil {
			return DiscoveryResult{HTTPStatus: resp.StatusCode}, errors.New("anthropic model discovery returned invalid JSON")
		}
		for _, raw := range payload.Data {
			id, caps, ok := anthropicModelMetadata(raw)
			if !ok {
				continue
			}
			models = append(models, DiscoveredModel{ID: id, Metadata: cloneRaw(raw), Capabilities: caps})
		}
		if !payload.HasMore {
			return DiscoveryResult{Models: models, Authoritative: true, HTTPStatus: resp.StatusCode}, nil
		}
		if payload.LastID == "" || payload.LastID == after {
			return DiscoveryResult{HTTPStatus: resp.StatusCode}, errors.New("anthropic model discovery pagination did not advance")
		}
		after = payload.LastID
	}
	return DiscoveryResult{}, errors.New("anthropic model discovery exceeded pagination limit")
}

func (*AnthropicAdapter) DiscoverModel(ctx context.Context, p Provider, modelID string, client *http.Client) (DiscoveredModel, error) {
	modelID, err := normalizeManualModel(modelID)
	if err != nil {
		return DiscoveredModel{}, err
	}
	base, err := normalizeBaseURL(p.BaseURL, "https://api.anthropic.com")
	if err != nil {
		return DiscoveredModel{}, err
	}
	endpoint := strings.TrimRight(endpointURL(base, "/v1/models"), "/") + "/" + url.PathEscape(modelID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return DiscoveredModel{}, err
	}
	setAnthropicHeaders(req, p.APIKey)
	resp, err := client.Do(req)
	if err != nil {
		return DiscoveredModel{}, errors.New("anthropic model detail request failed")
	}
	body, readErr := readAdapterBody(resp.Body)
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return DiscoveredModel{}, fmt.Errorf("anthropic model detail returned HTTP %d", resp.StatusCode)
	}
	if readErr != nil {
		return DiscoveredModel{}, readErr
	}
	id, caps, ok := anthropicModelMetadata(body)
	if !ok {
		return DiscoveredModel{}, errors.New("anthropic model detail returned invalid model metadata")
	}
	if id != modelID {
		return DiscoveredModel{}, errors.New("anthropic model detail returned a different model id")
	}
	return DiscoveredModel{ID: modelID, Metadata: cloneRaw(body), Capabilities: caps}, nil
}

func anthropicModelMetadata(raw json.RawMessage) (string, Capabilities, bool) {
	var item struct {
		ID           string                     `json:"id"`
		Capabilities map[string]json.RawMessage `json:"capabilities"`
	}
	if json.Unmarshal(raw, &item) != nil || strings.TrimSpace(item.ID) == "" {
		return "", Capabilities{}, false
	}
	caps := Capabilities{
		Chat: CapabilitySupported, Streaming: CapabilitySupported, Tools: CapabilityUnknown, Reasoning: CapabilityUnknown,
		InputText: CapabilitySupported, InputImage: CapabilityUnknown, InputAudio: CapabilityUnsupported, OutputText: CapabilitySupported,
	}
	if v, ok := capabilityBool(item.Capabilities, "tools"); ok {
		caps.Tools = boolCapability(v)
	}
	thinking, thinkingOK := capabilityBool(item.Capabilities, "thinking")
	effort, effortOK := capabilityBool(item.Capabilities, "effort")
	if thinkingOK || effortOK {
		caps.Reasoning = boolCapability(thinking || effort)
	}
	return strings.TrimSpace(item.ID), discoveredCapabilities(ProtocolAnthropic, raw, caps), true
}

func (*AnthropicAdapter) BuildChatRequest(ctx context.Context, route Route, in ChatRequest) (*http.Request, []string, error) {
	if err := validateAdapterSemantics(in, ProtocolAnthropic); err != nil {
		return nil, nil, err
	}
	if strings.TrimSpace(route.UpstreamModel) == "" {
		return nil, nil, errors.New("anthropic route has no upstream model")
	}
	base, err := normalizeBaseURL(route.ProviderBaseURL, "https://api.anthropic.com")
	if err != nil {
		return nil, nil, err
	}
	messages, system, historicalTools, err := anthropicMessages(in.Messages)
	if err != nil {
		return nil, nil, semanticConversionError(err)
	}
	if historicalTools && (explicitReasoning(in.ReasoningEffort) || in.ReasoningFallbackFromExplicit) {
		return nil, nil, semanticConversionError(errors.New("anthropic reasoning tool continuation cannot be represented without preserved thinking blocks"))
	}
	body := make(map[string]any)
	body["model"] = route.UpstreamModel
	body["messages"] = messages
	body["stream"] = in.Stream
	if system != "" {
		body["system"] = system
	}
	changes := make([]string, 0)
	if chatMessagesHaveImageDetail(in.Messages) {
		changes = append(changes, "image_url.detail:ignored_by_anthropic")
	}
	maxTokens, ok, err := rawInt(in.Raw, "max_completion_tokens", "max_tokens")
	if err != nil {
		return nil, nil, semanticConversionError(err)
	}
	if !ok {
		maxTokens = anthropicDefaultMaxTokens
		changes = append(changes, "max_tokens:defaulted_to_4096_for_anthropic")
	}
	body["max_tokens"] = maxTokens
	copyRawJSON(body, in.Raw, "temperature", "top_p", "top_k")
	if raw, ok := in.Raw["stop"]; ok {
		stops, err := stringSlice(raw)
		if err != nil {
			return nil, nil, semanticConversionError(err)
		}
		body["stop_sequences"] = stops
	}
	if len(in.Tools) > 0 {
		tools, err := anthropicTools(in.Tools)
		if err != nil {
			return nil, nil, semanticConversionError(err)
		}
		body["tools"] = tools
	}
	choice, err := anthropicToolChoice(in.ToolChoice)
	if err != nil {
		return nil, nil, semanticConversionError(err)
	}
	if choice != nil {
		body["tool_choice"] = choice
	}
	if parallel, exists, err := rawBool(in.Raw, "parallel_tool_calls"); err != nil {
		return nil, nil, semanticConversionError(err)
	} else if exists && !parallel {
		if choice == nil {
			choice = map[string]any{"type": "auto"}
		}
		choice["disable_parallel_tool_use"] = true
		body["tool_choice"] = choice
	}
	if err := anthropicReasoning(body, in.ReasoningEffort); err != nil {
		return nil, nil, semanticConversionError(err)
	}
	changes = append(changes, anthropicDroppedFields(in.Raw)...)
	req, err := jsonRequest(ctx, http.MethodPost, endpointURL(base, "/v1/messages"), body)
	if err != nil {
		return nil, nil, semanticConversionError(err)
	}
	setAnthropicHeaders(req, route.ProviderAPIKey)
	if in.Stream {
		req.Header.Set("Accept", "text/event-stream")
	}
	return req, changes, nil
}

func (*AnthropicAdapter) DecodeChatResponse(route Route, in ChatRequest, body []byte) ([]byte, Usage, string, error) {
	if err := explicitProviderResponseError(ProtocolAnthropic, body, route.ProviderAPIKey); err != nil {
		return nil, Usage{}, "", err
	}
	var msg anthropicMessageResponse
	if json.Unmarshal(body, &msg) != nil {
		return nil, Usage{}, "", protocolError("upstream_invalid_json", "anthropic chat response has invalid shape")
	}
	if msg.Type != "message" {
		return nil, Usage{}, "", protocolError("upstream_invalid_response", "anthropic chat response has invalid shape")
	}
	content, calls, err := decodeAnthropicContent(msg.Content)
	if err != nil {
		return nil, Usage{}, "", err
	}
	if err := validateAnthropicFinish(msg.StopReason, len(calls) > 0); err != nil {
		return nil, Usage{}, "", err
	}
	finish := anthropicFinish(msg.StopReason, len(calls) > 0)
	u := parseAnthropicUsage(msg.Usage)
	u = estimateMessageUsage(u, in.Messages, content, adapterEstimate)
	choice := map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": content}, "finish_reason": finish}
	if len(calls) > 0 {
		choice["message"].(map[string]any)["tool_calls"] = calls
	}
	out := map[string]any{
		"id": msg.ID, "object": "chat.completion", "created": time.Now().Unix(), "model": in.Model,
		"choices": []any{choice}, "usage": openAIUsageObject(u),
	}
	b, err := json.Marshal(out)
	return b, u, content, err
}

func (*AnthropicAdapter) NewStreamDecoder(route Route, in ChatRequest, r io.Reader) StreamDecoder {
	return &anthropicStreamDecoder{sse: NewSSEReader(r), model: in.Model, providerKey: route.ProviderAPIKey, created: time.Now().Unix(), blocks: make(map[int]*anthropicStreamBlock), exposeUsage: wantsStreamUsage(in.Raw), diagnostic: newStreamDiagnosticState(1)}
}

type anthropicMessageResponse struct {
	ID         string            `json:"id"`
	Type       string            `json:"type"`
	Content    []json.RawMessage `json:"content"`
	StopReason string            `json:"stop_reason"`
	Usage      json.RawMessage   `json:"usage"`
}

type anthropicStreamBlock struct {
	kind         string
	toolIndex    int
	initialInput bool
	emptyInput   bool
	arguments    bytes.Buffer
	closed       bool
}
type anthropicStreamDecoder struct {
	streamProgressCallback
	sse           *SSEReader
	model, id     string
	providerKey   string
	created       int64
	usage         Usage
	blocks        map[int]*anthropicStreamBlock
	callIDs       map[string]bool
	callIDBytes   int
	argumentBytes int
	openTools     int
	finished      bool
	exposeUsage   bool
	diagnostic    streamDiagnosticState
}

func (d *anthropicStreamDecoder) StreamEvidence() StreamEvidence { return d.diagnostic.snapshot() }

// The limit covers the whole stream, including parallel and already closed
// calls. Freeing a validation buffer does not restore the budget.
func (d *anthropicStreamDecoder) countArguments(n int) error {
	if n > maxSSEEventBytes-d.argumentBytes {
		return protocolError("upstream_event_too_large", "anthropic stream tool arguments exceed size limit")
	}
	d.argumentBytes += n
	return nil
}

func (d *anthropicStreamDecoder) startTool(block *anthropicStreamBlock, id, name string, input json.RawMessage) (map[string]any, error) {
	if strings.TrimSpace(id) == "" || strings.TrimSpace(name) == "" || d.callIDs[id] {
		return nil, protocolError("upstream_invalid_response", "anthropic tool_use has a missing name or invalid id")
	}
	if len(id) > maxSSEEventBytes-d.callIDBytes {
		return nil, protocolError("upstream_event_too_large", "anthropic stream tool ids exceed size limit")
	}
	// Most streams send {} before the first fragment. Keep accepting a
	// missing placeholder when fragments follow, but only an explicit {}
	// permits a call with no arguments at all.
	args := ""
	if len(input) != 0 {
		if !validNativeToolInput(input) {
			return nil, protocolError("upstream_invalid_response", "anthropic tool_use input must be a JSON object")
		}
		args = compactRaw(input, maxSSEEventBytes)
		if args == "{}" {
			block.emptyInput = true
			args = ""
		} else {
			if err := d.countArguments(len(args)); err != nil {
				return nil, err
			}
			block.initialInput = true
		}
	}
	if d.callIDs == nil {
		d.callIDs = make(map[string]bool)
	}
	block.toolIndex = len(d.callIDs)
	d.callIDs[id] = true
	d.callIDBytes += len(id)
	d.openTools++
	call := map[string]any{"index": block.toolIndex, "id": id, "type": "function", "function": map[string]any{"name": name, "arguments": args}}
	return map[string]any{"tool_calls": []any{call}}, nil
}

func (d *anthropicStreamDecoder) Next() ([]byte, string, *Usage, bool, bool, error) {
	for {
		event, data, err := d.sse.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = missingStreamTerminal(ProtocolAnthropic)
			}
			return nil, "", nil, false, false, err
		}
		if event == "error" {
			return nil, "", nil, false, false, newProviderStreamError(ProtocolAnthropic, data, d.providerKey, false)
		}
		var envelope struct {
			Type  json.RawMessage `json:"type"`
			Error json.RawMessage `json:"error"`
		}
		if json.Unmarshal(data, &envelope) != nil {
			return nil, "", nil, false, false, protocolError("upstream_invalid_json", "anthropic stream returned invalid JSON")
		}
		// Even a message_stop event can carry an explicit provider error.
		// Detect it before recording completion or considering a replay.
		if providerErrorEnvelope(envelope.Error, envelope.Type) {
			return nil, "", nil, false, false, newProviderStreamError(ProtocolAnthropic, data, d.providerKey, false)
		}
		var payloadType string
		if len(envelope.Type) != 0 && json.Unmarshal(envelope.Type, &payloadType) != nil {
			return nil, "", nil, false, false, protocolError("upstream_invalid_json", "anthropic stream returned invalid JSON")
		}
		if event == "" {
			event = payloadType
		}
		if d.finished && (event == "message_start" || event == "content_block_start" || event == "content_block_delta" || event == "content_block_stop") {
			return nil, "", nil, false, false, protocolError("upstream_invalid_response", "anthropic stream returned content after its stop reason")
		}
		switch event {
		case "ping":
			continue
		case "message_start":
			var v struct {
				Message struct {
					ID    string          `json:"id"`
					Usage json.RawMessage `json:"usage"`
				} `json:"message"`
			}
			if json.Unmarshal(data, &v) != nil || v.Message.ID == "" {
				return nil, "", nil, false, false, protocolError("upstream_invalid_response", "anthropic message_start has invalid shape")
			}
			d.id = v.Message.ID
			d.usage = mergeAnthropicUsage(d.usage, v.Message.Usage)
			d.diagnostic.observeChoice(0, "")
			d.diagnostic.observeUsage(d.usage)
			out := openAIChunk(d.id, d.created, d.model, map[string]any{"role": "assistant"}, nil, nil)
			return out, "", usagePtrIfKnown(d.usage), true, false, nil
		case "content_block_start":
			var v struct {
				Index        *int            `json:"index"`
				ContentBlock json.RawMessage `json:"content_block"`
			}
			if json.Unmarshal(data, &v) != nil || v.Index == nil || *v.Index < 0 || d.blocks[*v.Index] != nil {
				return nil, "", nil, false, false, protocolError("upstream_invalid_response", "anthropic content_block_start has invalid shape")
			}
			if len(d.blocks) >= maxAnthropicStreamBlocks {
				return nil, "", nil, false, false, protocolError("upstream_event_too_large", "anthropic stream has too many content blocks")
			}
			var block struct {
				Type, ID, Name string
				Text           string          `json:"text"`
				Thinking       string          `json:"thinking"`
				Data           string          `json:"data"`
				Input          json.RawMessage `json:"input"`
			}
			if json.Unmarshal(v.ContentBlock, &block) != nil {
				return nil, "", nil, false, false, protocolError("upstream_invalid_response", "anthropic content block has invalid shape")
			}
			streamBlock := &anthropicStreamBlock{kind: block.Type}
			d.blocks[*v.Index] = streamBlock
			switch block.Type {
			case "text":
				if block.Text == "" {
					continue
				}
				d.reportProgress()
				return openAIChunk(d.id, d.created, d.model, map[string]any{"content": block.Text}, nil, nil), block.Text, nil, true, false, nil
			case "tool_use":
				delta, err := d.startTool(streamBlock, block.ID, block.Name, block.Input)
				if err != nil {
					return nil, "", nil, false, false, err
				}
				d.reportProgress()
				return openAIChunk(d.id, d.created, d.model, delta, nil, nil), "", nil, true, false, nil
			case "thinking", "redacted_thinking":
				if (block.Type == "thinking" && block.Thinking != "") || (block.Type == "redacted_thinking" && block.Data != "") {
					d.reportProgress()
				}
				continue
			default:
				return nil, "", nil, false, false, protocolError("upstream_invalid_response", "anthropic stream content block type is not representable")
			}
		case "content_block_delta":
			var v struct {
				Index *int `json:"index"`
				Delta struct {
					Type        string  `json:"type"`
					Text        string  `json:"text"`
					PartialJSON *string `json:"partial_json"`
					Signature   string  `json:"signature"`
					Thinking    string  `json:"thinking"`
				} `json:"delta"`
			}
			if json.Unmarshal(data, &v) != nil {
				return nil, "", nil, false, false, protocolError("upstream_invalid_response", "anthropic content block delta has invalid shape")
			}
			var block *anthropicStreamBlock
			if v.Index != nil {
				block = d.blocks[*v.Index]
			}
			// Ignoring an unknown tool delta could turn a missing input
			// into an apparently complete zero-argument invocation.
			if block != nil && block.kind == "tool_use" && v.Delta.Type != "input_json_delta" {
				return nil, "", nil, false, false, protocolError("upstream_invalid_response", "anthropic tool argument delta has an unsupported type")
			}
			switch v.Delta.Type {
			case "text_delta":
				if block != nil && (block.closed || block.kind != "text") {
					return nil, "", nil, false, false, protocolError("upstream_invalid_response", "anthropic text delta targets an incompatible block")
				}
				if v.Delta.Text != "" {
					d.reportProgress()
				}
				return openAIChunk(d.id, d.created, d.model, map[string]any{"content": v.Delta.Text}, nil, nil), v.Delta.Text, nil, true, false, nil
			case "input_json_delta":
				if block == nil || block.closed || block.kind != "tool_use" || block.initialInput || v.Delta.PartialJSON == nil {
					return nil, "", nil, false, false, protocolError("upstream_invalid_response", "anthropic tool argument delta has no matching tool block")
				}
				fragment := *v.Delta.PartialJSON
				if err := d.countArguments(len(fragment)); err != nil {
					return nil, "", nil, false, false, err
				}
				block.arguments.WriteString(fragment)
				delta := map[string]any{"tool_calls": []any{map[string]any{"index": block.toolIndex, "function": map[string]any{"arguments": fragment}}}}
				if fragment != "" {
					d.reportProgress()
				}
				return openAIChunk(d.id, d.created, d.model, delta, nil, nil), "", nil, true, false, nil
			case "thinking_delta":
				if block != nil && block.kind == "thinking" && !block.closed && v.Delta.Thinking != "" {
					d.reportProgress()
				}
				continue
			case "signature_delta":
				continue
			default:
				continue
			}
		case "content_block_stop":
			var v struct {
				Index *int `json:"index"`
			}
			if json.Unmarshal(data, &v) != nil || v.Index == nil {
				return nil, "", nil, false, false, protocolError("upstream_invalid_response", "anthropic content_block_stop has invalid shape")
			}
			block := d.blocks[*v.Index]
			if block == nil || block.closed {
				return nil, "", nil, false, false, protocolError("upstream_invalid_response", "anthropic content_block_stop has no matching open block")
			}
			block.closed = true
			if block.kind == "tool_use" {
				d.openTools--
				if block.initialInput {
					continue
				}
				if block.arguments.Len() == 0 {
					if !block.emptyInput {
						return nil, "", nil, false, false, protocolError("upstream_incomplete_response", "anthropic tool block ended without input")
					}
					if err := d.countArguments(len("{}")); err != nil {
						return nil, "", nil, false, false, err
					}
					delta := map[string]any{"tool_calls": []any{map[string]any{"index": block.toolIndex, "function": map[string]any{"arguments": "{}"}}}}
					return openAIChunk(d.id, d.created, d.model, delta, nil, nil), "", nil, true, false, nil
				}
				valid := validNativeToolInput(block.arguments.Bytes())
				block.arguments = bytes.Buffer{}
				if !valid {
					return nil, "", nil, false, false, protocolError("upstream_invalid_response", "anthropic streamed tool arguments must be one complete JSON object")
				}
			}
			continue
		case "message_delta":
			var v struct {
				Delta struct {
					StopReason string `json:"stop_reason"`
				} `json:"delta"`
				Usage json.RawMessage `json:"usage"`
			}
			if json.Unmarshal(data, &v) != nil {
				return nil, "", nil, false, false, protocolError("upstream_invalid_response", "anthropic message_delta has invalid shape")
			}
			d.usage = mergeAnthropicUsage(d.usage, v.Usage)
			d.diagnostic.observeUsage(d.usage)
			var finish any
			if v.Delta.StopReason != "" {
				if d.finished || d.openTools != 0 {
					return nil, "", nil, false, false, protocolError("upstream_invalid_response", "anthropic stop reason is repeated or precedes a tool block stop")
				}
				if err := validateAnthropicFinish(v.Delta.StopReason, len(d.callIDs) != 0); err != nil {
					return nil, "", nil, false, false, err
				}
				d.finished = true
				d.diagnostic.observeChoice(0, v.Delta.StopReason)
				finish = anthropicFinish(v.Delta.StopReason, len(d.callIDs) != 0)
			}
			var publicUsage *Usage
			if d.exposeUsage {
				publicUsage = usagePtrIfKnown(d.usage)
			}
			// A usage update can accompany an already selected stream, but
			// it cannot select a route or establish an output by itself.
			return openAIChunk(d.id, d.created, d.model, map[string]any{}, finish, publicUsage), "", usagePtrIfKnown(d.usage), finish != nil, false, nil
		case "message_stop":
			if len(d.callIDs) != 0 && !d.finished {
				return nil, "", nil, false, false, protocolError("upstream_incomplete_response", "anthropic tool stream ended before its stop reason")
			}
			d.diagnostic.terminalReceived = true
			return nil, "", usagePtrIfKnown(d.usage), false, true, nil
		default:
			continue
		}
	}
}

// Only object arguments can be represented as native function inputs.
// Keep the JSON intact, including integers outside float64 precision.
func validNativeToolInput(raw []byte) bool {
	value := bytes.TrimSpace(raw)
	return len(value) > 0 && value[0] == '{' && json.Valid(raw)
}

func anthropicMessages(in []ChatMessage) ([]map[string]any, string, bool, error) {
	out := make([]map[string]any, 0, len(in))
	var systems []string
	seenConversation := false
	historicalTools := false
	for i, m := range in {
		switch m.Role {
		case "system", "developer":
			if seenConversation {
				return nil, "", false, errors.New("anthropic cannot preserve a non-leading system message")
			}
			s, err := requireTextContent(m.Content, fmt.Sprintf("message %d", i))
			if err != nil {
				return nil, "", false, err
			}
			systems = append(systems, s)
		case "user":
			seenConversation = true
			content, err := anthropicUserContent(m.Content, fmt.Sprintf("message %d", i))
			if err != nil {
				return nil, "", false, err
			}
			out = append(out, map[string]any{"role": "user", "content": content})
		case "assistant":
			seenConversation = true
			blocks := make([]any, 0, len(m.ToolCalls)+1)
			s, err := requireTextContent(m.Content, fmt.Sprintf("message %d", i))
			if err != nil {
				return nil, "", false, err
			}
			if s != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": s})
			}
			for _, call := range m.ToolCalls {
				if call.ID == "" || call.Function.Name == "" {
					return nil, "", false, errors.New("assistant tool call is missing id or name")
				}
				args := json.RawMessage(call.Function.Arguments)
				if !validNativeToolInput(args) {
					return nil, "", false, errors.New("assistant tool arguments must be one complete JSON object")
				}
				blocks = append(blocks, map[string]any{"type": "tool_use", "id": call.ID, "name": call.Function.Name, "input": args})
				historicalTools = true
			}
			out = append(out, map[string]any{"role": "assistant", "content": blocks})
		case "tool":
			seenConversation = true
			if m.ToolCallID == "" {
				return nil, "", false, errors.New("tool message is missing tool_call_id")
			}
			s, err := requireTextContent(m.Content, fmt.Sprintf("message %d", i))
			if err != nil {
				return nil, "", false, err
			}
			out = append(out, map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": m.ToolCallID, "content": s}}})
			historicalTools = true
		default:
			return nil, "", false, fmt.Errorf("anthropic does not support message role %q", m.Role)
		}
	}
	return out, strings.Join(systems, "\n\n"), historicalTools, nil
}

func anthropicUserContent(content any, where string) (any, error) {
	canonical, originalString, err := parseChatContent(content)
	if err != nil {
		return nil, fmt.Errorf("%s contains invalid content: %w", where, err)
	}
	if originalString {
		if len(canonical) == 0 {
			return "", nil
		}
		return canonical[0].Text, nil
	}
	blocks := make([]any, 0, len(canonical))
	for _, part := range canonical {
		switch part.Type {
		case "text":
			blocks = append(blocks, map[string]any{"type": "text", "text": part.Text})
		case "image_url":
			if part.ImageURL == nil {
				return nil, fmt.Errorf("%s contains an empty image block", where)
			}
			image, err := validateImageData(*part.ImageURL)
			if err != nil {
				return nil, fmt.Errorf("%s contains invalid image data: %w", where, err)
			}
			blocks = append(blocks, map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": image.mimeType, "data": image.base64Data}})
		case "input_audio":
			return nil, fmt.Errorf("%s contains non-text input_audio, which the Anthropic adapter cannot represent", where)
		default:
			return nil, fmt.Errorf("%s contains unsupported content type %q", where, part.Type)
		}
	}
	return blocks, nil
}

func anthropicTools(rawTools []json.RawMessage) ([]map[string]any, error) {
	out := make([]map[string]any, 0, len(rawTools))
	for _, raw := range rawTools {
		var t struct {
			Type     string `json:"type"`
			Function struct {
				Name, Description string
				Parameters        json.RawMessage `json:"parameters"`
				Strict            bool            `json:"strict"`
			} `json:"function"`
		}
		if json.Unmarshal(raw, &t) != nil || t.Type != "function" || t.Function.Name == "" {
			return nil, errors.New("anthropic only supports valid function tools")
		}
		if t.Function.Strict {
			return nil, errors.New("anthropic cannot guarantee OpenAI strict tool schema semantics")
		}
		schema := t.Function.Parameters
		if len(schema) == 0 {
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		if !json.Valid(schema) {
			return nil, errors.New("tool parameters are invalid JSON")
		}
		out = append(out, map[string]any{"name": t.Function.Name, "description": t.Function.Description, "input_schema": schema})
	}
	return out, nil
}

func anthropicToolChoice(raw json.RawMessage) (map[string]any, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		switch s {
		case "none", "auto":
			return map[string]any{"type": s}, nil
		case "required":
			return map[string]any{"type": "any"}, nil
		default:
			return nil, fmt.Errorf("unsupported tool_choice %q", s)
		}
	}
	var v struct {
		Type     string `json:"type"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if json.Unmarshal(raw, &v) != nil || v.Type != "function" || v.Function.Name == "" {
		return nil, errors.New("invalid tool_choice")
	}
	return map[string]any{"type": "tool", "name": v.Function.Name}, nil
}

func anthropicReasoning(body map[string]any, effort string) error {
	switch strings.TrimSpace(effort) {
	case "", "default":
		return nil
	case "none":
		body["thinking"] = map[string]any{"type": "disabled"}
		return nil
	case "low", "medium", "high", "xhigh":
		body["thinking"] = map[string]any{"type": "adaptive"}
		body["output_config"] = map[string]any{"effort": effort}
		return nil
	case "minimal":
		return errors.New("anthropic has no documented minimal reasoning effort")
	default:
		return fmt.Errorf("unsupported reasoning_effort %q", effort)
	}
}

func decodeAnthropicContent(blocks []json.RawMessage) (string, []ToolCall, error) {
	var text strings.Builder
	calls := make([]ToolCall, 0)
	seenIDs := make(map[string]bool)
	for _, raw := range blocks {
		var b struct {
			Type, Text, ID, Name string
			Input                json.RawMessage `json:"input"`
		}
		if json.Unmarshal(raw, &b) != nil {
			return "", nil, protocolError("upstream_invalid_response", "anthropic content block has invalid shape")
		}
		switch b.Type {
		case "text":
			text.WriteString(b.Text)
		case "tool_use":
			if strings.TrimSpace(b.ID) == "" || strings.TrimSpace(b.Name) == "" || seenIDs[b.ID] || !validNativeToolInput(b.Input) {
				return "", nil, protocolError("upstream_invalid_response", "anthropic tool_use has invalid shape")
			}
			seenIDs[b.ID] = true
			calls = append(calls, ToolCall{ID: b.ID, Type: "function", Function: ToolFunctionCall{Name: b.Name, Arguments: compactRaw(b.Input, 1<<20)}})
		case "thinking", "redacted_thinking":
		default:
			return "", nil, protocolError("upstream_invalid_response", "anthropic content block type is not representable")
		}
	}
	return text.String(), calls, nil
}

func validateAnthropicFinish(reason string, hasTools bool) error {
	// Preserve the historical stop fallback for new plain-text reasons.
	// Unknown or missing reasons cannot authorize a completed tool call.
	if !hasTools && reason != "tool_use" && reason != "" {
		return nil
	}
	switch reason {
	case "":
		return protocolError("upstream_incomplete_response", "anthropic message has no stop reason")
	case "tool_use":
		if !hasTools {
			return protocolError("upstream_invalid_response", "anthropic tool_use stop reason has no tool blocks")
		}
	case "end_turn", "stop_sequence", "pause_turn", "max_tokens", "model_context_window_exceeded", "refusal":
	default:
		return protocolError("upstream_invalid_response", "anthropic message has an unsupported stop reason")
	}
	return nil
}

func anthropicFinish(reason string, hasTools bool) string {
	// A valid JSON object may still be incomplete at the model's token
	// limit. Preserve truncation or refusal even when tool blocks exist.
	switch reason {
	case "max_tokens", "model_context_window_exceeded":
		return "length"
	case "refusal":
		return "content_filter"
	}
	if hasTools && reason == "tool_use" {
		return "tool_calls"
	}
	return "stop"
}

func parseAnthropicUsage(raw json.RawMessage) Usage {
	var wire struct {
		Input         *int64 `json:"input_tokens"`
		Output        *int64 `json:"output_tokens"`
		CacheCreate   *int64 `json:"cache_creation_input_tokens"`
		CacheRead     *int64 `json:"cache_read_input_tokens"`
		OutputDetails struct {
			Thinking *int64 `json:"thinking_tokens"`
		} `json:"output_tokens_details"`
	}
	if json.Unmarshal(raw, &wire) != nil {
		return Usage{}
	}
	var input *int64
	if wire.Input != nil || wire.CacheCreate != nil || wire.CacheRead != nil {
		n := value64(wire.Input) + value64(wire.CacheCreate) + value64(wire.CacheRead)
		input = &n
	}
	u := Usage{InputTokens: input, OutputTokens: wire.Output, ReasoningTokens: wire.OutputDetails.Thinking}
	if input != nil || wire.Output != nil {
		u.Quality = "real"
	}
	return u
}

func mergeAnthropicUsage(old Usage, raw json.RawMessage) Usage {
	n := parseAnthropicUsage(raw)
	if n.InputTokens != nil {
		old.InputTokens = n.InputTokens
	}
	if n.OutputTokens != nil {
		old.OutputTokens = n.OutputTokens
	}
	if n.ReasoningTokens != nil {
		old.ReasoningTokens = n.ReasoningTokens
	}
	if old.InputTokens != nil || old.OutputTokens != nil {
		old.Quality = "real"
	}
	return old
}

func setAnthropicHeaders(req *http.Request, key string) {
	if key != "" {
		req.Header.Set("x-api-key", key)
	}
	req.Header.Set("anthropic-version", anthropicVersion)
}
func capabilityBool(m map[string]json.RawMessage, key string) (bool, bool) {
	raw, ok := m[key]
	if !ok {
		return false, false
	}
	var v bool
	if json.Unmarshal(raw, &v) != nil {
		return false, false
	}
	return v, true
}
func boolCapability(v bool) string {
	if v {
		return CapabilitySupported
	}
	return CapabilityUnsupported
}
func copyRawJSON(dst map[string]any, src map[string]json.RawMessage, names ...string) {
	for _, n := range names {
		if raw, ok := src[n]; ok {
			var v any
			if json.Unmarshal(raw, &v) == nil {
				dst[n] = v
			}
		}
	}
}
func explicitReasoning(v string) bool { return v != "" && v != "default" && v != "none" }
func value64(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}
func usagePtrIfKnown(u Usage) *Usage {
	if u.InputTokens == nil && u.OutputTokens == nil && u.ReasoningTokens == nil {
		return nil
	}
	return &u
}
func openAIUsageObject(u Usage) map[string]any {
	m := map[string]any{}
	if u.InputTokens != nil {
		m["prompt_tokens"] = *u.InputTokens
	}
	if u.OutputTokens != nil {
		m["completion_tokens"] = *u.OutputTokens
	}
	if u.InputTokens != nil && u.OutputTokens != nil {
		m["total_tokens"] = *u.InputTokens + *u.OutputTokens
	}
	if u.ReasoningTokens != nil {
		m["completion_tokens_details"] = map[string]any{"reasoning_tokens": *u.ReasoningTokens}
	}
	return m
}
func openAIChunk(id string, created int64, model string, delta map[string]any, finish any, usage *Usage) []byte {
	choice := map[string]any{"index": 0, "delta": delta, "finish_reason": finish}
	out := map[string]any{"id": id, "object": "chat.completion.chunk", "created": created, "model": model, "choices": []any{choice}}
	if usage != nil {
		out["usage"] = openAIUsageObject(*usage)
	}
	b, _ := json.Marshal(out)
	return b
}
func anthropicDroppedFields(raw map[string]json.RawMessage) []string {
	known := map[string]bool{"model": true, "messages": true, "stream": true, "stream_options": true, "tools": true, "tool_choice": true, "reasoning_effort": true, "max_completion_tokens": true, "max_tokens": true, "temperature": true, "top_p": true, "top_k": true, "stop": true, "parallel_tool_calls": true}
	var out []string
	for k := range raw {
		if !known[k] {
			out = append(out, k+":dropped_unsupported_for_anthropic")
		}
	}
	return sortedChanges(out)
}

package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/FeatherGate/FeatherGate/internal/admission"
)

const nativeResponsesBodyLimit = 32 << 20
const nativeResponsesFrameLimit = 4 << 20

// HTTPStatus is the upstream status; Committed records whether it was actually
// sent downstream. Callers must never send a second error after Committed.
type nativeResponsesResult struct {
	HTTPStatus int
	Usage      Usage
	Attempt    AttemptLog
	Err        error
	Committed  bool
	Timing     streamDeliveryTiming
}

// executeNativeResponses performs exactly one native request. Its resource,
// query, body and header allowlist are prepared by the authorization handler.
// It deliberately has no dependency on the Chat request/response adapters.
func (g *Gateway) executeNativeResponses(ctx context.Context, w http.ResponseWriter, route Route, method, resource, query string, body []byte, stream bool, headers http.Header, remember func(context.Context, json.RawMessage) error) (result nativeResponsesResult) {
	started := time.Now()
	result.Usage = Usage{Quality: "unknown"}
	result.Attempt = AttemptLog{Ordinal: 1, RouteID: route.ID, RouteAlias: route.Alias, ProviderID: route.ProviderID, ProviderName: route.ProviderName, Status: "failed", Diagnostics: &AttemptDiagnostics{Version: 1}}
	defer func() {
		result.Attempt.DurationMS = time.Since(started).Milliseconds()
		if result.Attempt.Status == "success" {
			g.cooldowns.success(route.ID)
		}
	}()
	ctx, stopRequest := g.requestTimeoutContext(ctx, started)
	defer stopRequest()
	to := g.routeTimeouts(ctx, route)
	bounded, stopAttempt := attemptTimeoutContext(ctx, started, to, route)
	defer stopAttempt()
	attemptCtx, cancel := context.WithCancelCause(bounded)
	defer cancel(nil)
	var watchdog *streamWatchdog
	if stream {
		watchdog = newStreamWatchdog(attemptCtx, cancel, to.StreamIdle)
		defer watchdog.stop(&result.Attempt, started)
	}
	dispatched := 0
	fail := func(err error, stage string) {
		if errors.Is(context.Cause(ctx), errUpstreamMaxDurationTimeout) {
			err = context.Cause(ctx)
		}
		result.Err = failAttempt(&result.Attempt, ctx, attemptCtx, err, stage)
		if result.Attempt.Diagnostics.TimeoutStage != "" {
			result.Err = upstreamTimeoutError(result.Attempt.Diagnostics, dispatched)
			g.recordRouteFailure(ctx, &result.Attempt, 0, "")
		}
	}
	registrationFailure := func() {
		if attemptCtx.Err() != nil {
			fail(context.Cause(attemptCtx), "ownership")
			return
		}
		fail(&diagnosticError{code: "native_object_registration_failed", stage: "ownership", source: "gateway"}, "ownership")
	}
	base, err := normalizeBaseURL(route.ProviderBaseURL, "https://api.openai.com/v1")
	if err != nil {
		fail(err, "prepare")
		return
	}
	target := openAIEndpointURL(base, resource)
	if query != "" {
		target += "?" + query
	}
	req, err := http.NewRequestWithContext(attemptCtx, method, target, bytes.NewReader(body))
	if err != nil {
		fail(err, "prepare")
		return
	}
	if isPlaygroundRun(ctx) {
		result.Attempt.UpstreamRequest = newUpstreamRequestDebug(method, target, body, route.ProviderAPIKey)
	}
	// Defense in depth: these are the complete native request header surface,
	// even if a caller accidentally supplies cookies or incoming authorization.
	for _, name := range []string{"Content-Type", "Accept", "OpenAI-Beta", "Last-Event-ID", "X-Client-Request-Id", "Idempotency-Key"} {
		for _, value := range headers.Values(name) {
			req.Header.Add(name, value)
		}
	}
	if len(body) != 0 && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	}
	req.Header.Set("Authorization", "Bearer "+route.ProviderAPIKey)
	if err := context.Cause(attemptCtx); err != nil {
		fail(err, "prepare")
		return
	}
	// This transport performs exactly one request with a known body.
	if len(body) > 0 {
		admission.Encoded(attemptCtx, cap(body))
		if !isPlaygroundRun(ctx) {
			admission.Selected(attemptCtx)
		}
	}
	dispatched++
	attemptCtx.Value(upstreamTimeoutKey{}).(*upstreamTimeoutState).connect.start = time.Now()
	resp, err := g.httpClient(to.Connect).Do(req)
	if err != nil {
		fail(streamReadError(attemptCtx, err), "headers")
		return
	}
	defer resp.Body.Close()
	// Closing the body is essential for readers/transports which do not wake
	// their pending Read when the request's context is cancelled.
	stopClose := closeOnCancel(attemptCtx, resp.Body)
	defer stopClose()
	result.HTTPStatus, result.Attempt.HTTPStatus = resp.StatusCode, resp.StatusCode
	captureUpstreamID(&result.Attempt, resp.Header, route.ProviderAPIKey)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxProviderErrorBodyBytes+1))
		if attemptCtx.Err() != nil {
			fail(context.Cause(attemptCtx), "response_body")
			return
		}
		failHTTPAttempt(&result.Attempt, resp.StatusCode)
		captureProviderHTTPError(&result.Attempt, resp.Header, raw, route.ProviderAPIKey)
		result.Err = &APIError{Status: resp.StatusCode, Type: "upstream_error", Code: "upstream_http_error", Message: safeHTTPStatus(resp.StatusCode), UpstreamStatus: resp.StatusCode, RetryAfter: safeUpstreamRetryAfter(resp.Header.Get("Retry-After"), time.Now())}
		return
	}
	commit := func() {
		if result.Committed {
			return
		}
		for _, name := range []string{"Content-Type", "Cache-Control", "X-Request-Id", "OpenAI-Request-Id", "Request-Id", "Retry-After"} {
			for _, value := range resp.Header.Values(name) {
				if !strings.Contains(value, route.ProviderAPIKey) || route.ProviderAPIKey == "" {
					w.Header().Add(name, value)
				}
			}
		}
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
		}
		w.WriteHeader(resp.StatusCode)
		result.Committed = true
	}
	write := func(raw []byte, flush, visibleText bool) bool {
		if err := attemptCtx.Err(); err != nil {
			fail(context.Cause(attemptCtx), "stream")
			return false
		}
		commit()
		var n int
		var writeErr error
		// The internal Playground receives ownership of the non-stream result.
		// No io.Writer is allowed to retain a caller's mutable slice.
		if target, ok := w.(interface{ takeNativeBody([]byte) }); ok && !stream {
			target.takeNativeBody(raw)
			n = len(raw)
		} else {
			n, writeErr = w.Write(raw)
		}
		if writeErr == nil && n != len(raw) {
			writeErr = io.ErrShortWrite
		}
		if writeErr == nil && flush {
			writeErr = http.NewResponseController(w).Flush()
			if errors.Is(writeErr, http.ErrNotSupported) {
				writeErr = nil
			}
		}
		if writeErr != nil {
			fail(writeErr, "downstream_write")
			return false
		}
		if visibleText {
			result.Timing.firstVisibleText = time.Now()
		}
		if attemptCtx.Err() != nil {
			fail(context.Cause(attemptCtx), "downstream_write")
			return false
		}
		return true
	}
	if !stream {
		raw, readErr := readProviderBody(attemptCtx, resp, nativeResponsesBodyLimit)
		if readErr != nil {
			fail(streamReadError(attemptCtx, readErr), "response_body")
			return
		}
		if len(raw) > nativeResponsesBodyLimit {
			fail(protocolError("upstream_response_too_large", "upstream response exceeds the 32 MiB limit"), "decode")
			return
		}
		if resp.StatusCode == http.StatusNoContent && len(bytes.TrimSpace(raw)) == 0 {
			if method != http.MethodDelete {
				fail(nativeResponsesInvalidEnvelope(), "decode")
				return
			}
			if attemptCtx.Err() != nil {
				fail(context.Cause(attemptCtx), "decode")
				return
			}
			commit()
			result.Attempt.Status = "success"
			return
		}
		var root map[string]json.RawMessage
		if json.Unmarshal(raw, &root) != nil || root == nil {
			fail(protocolError("upstream_invalid_response", "upstream returned an invalid native JSON response"), "decode")
			return
		}
		if err := nativeResponsesValidateEnvelope(method, resource, root); err != nil {
			fail(err, "decode")
			return
		}
		if remember != nil {
			if err := remember(attemptCtx, raw); err != nil {
				registrationFailure()
				return
			}
		}
		result.Usage = nativeResponsesUsage(root)
		status := nativeResponsesString(root["status"])
		terminalErr := nativeResponsesTerminalError(status, root)
		if terminalErr != nil {
			captureProviderHTTPError(&result.Attempt, resp.Header, raw, route.ProviderAPIKey)
			raw = nativeResponsesSanitizeErrors(raw, route.ProviderAPIKey)
		}
		if !write(raw, false, false) {
			return
		}
		if terminalErr != nil {
			fail(terminalErr, "decode")
			return
		}
		result.Attempt.Status = "success"
		return
	}
	evidence := &StreamEvidence{DeliveryMode: "native_responses", TimingVersion: 1}
	result.Attempt.Diagnostics.Stream = evidence
	headersMS := time.Since(started).Milliseconds()
	evidence.HeadersMS = &headersMS
	reader := bufio.NewReaderSize(resp.Body, 32<<10)
	for {
		frame, readErr := readNativeResponsesFrame(reader, nativeResponsesFrameLimit)
		if len(frame) == 0 {
			if readErr == nil {
				continue
			}
			if errors.Is(readErr, io.EOF) {
				readErr = protocolError("upstream_missing_terminal", "upstream native stream ended before a terminal event")
			}
			fail(streamReadError(attemptCtx, readErr), "stream")
			return
		}
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			fail(streamReadError(attemptCtx, readErr), "stream")
			return
		}
		received := time.Now()
		largeFrame := len(frame) > 128<<10 && !isPlaygroundRun(ctx)
		if largeFrame {
			admission.Observe(ctx, int64(cap(frame)), int64(len(frame))*3)
		}
		data, event := nativeResponsesFrameData(frame)
		declaredEvent := event
		visibleText := false
		var root map[string]json.RawMessage
		terminal, terminalFailure := false, error(nil)
		if json.Unmarshal(data, &root) == nil && root != nil {
			if evidence.FirstEventMS == nil {
				value := time.Since(started).Milliseconds()
				evidence.FirstEventMS = &value
			}
			if kind := nativeResponsesString(root["type"]); kind != "" {
				if nativeResponsesKnownResponseEvent(event) && kind != event {
					fail(nativeResponsesInvalidEnvelope(), "stream")
					return
				}
				event = kind
			}
			object := root
			rememberRaw := json.RawMessage(data)
			var wrapped map[string]json.RawMessage
			if json.Unmarshal(root["response"], &wrapped) == nil && wrapped != nil {
				object, rememberRaw = wrapped, root["response"]
			}
			if nativeResponsesKnownResponseEvent(event) {
				if wrapped == nil || nativeResponsesValidateResponse(wrapped) != nil || !nativeResponsesEventStatusMatches(event, nativeResponsesString(wrapped["status"])) {
					fail(nativeResponsesInvalidEnvelope(), "stream")
					return
				}
			}
			if nativeResponsesValidTimingEvent(event, declaredEvent) {
				if result.Timing.firstEvent.IsZero() {
					result.Timing.firstEvent = received
				}
				if result.Timing.firstVisibleText.IsZero() {
					visibleText = nativeResponsesVisibleText(event, root, object)
				}
			}
			if remember != nil {
				if err := remember(attemptCtx, rememberRaw); err != nil {
					registrationFailure()
					return
				}
			}
			usage := nativeResponsesUsage(object)
			if usage.Quality == "real" {
				result.Usage = usage
				evidence.UsageReceived = true
			}
			switch event {
			case "response.completed":
				terminal = true
				terminalFailure = nativeResponsesTerminalError(nativeResponsesString(object["status"]), object)
			case "response.failed", "response.incomplete", "error", "response.error":
				terminal = true
				terminalFailure = protocolError("upstream_provider_error", "upstream native response failed")
				if event == "response.incomplete" {
					terminalFailure = protocolError("upstream_incomplete_response", "upstream native response is incomplete")
				}
			}
			if terminalFailure != nil {
				captureProviderHTTPError(&result.Attempt, resp.Header, rememberRaw, route.ProviderAPIKey)
				cleaned := nativeResponsesSanitizeErrors(data, route.ProviderAPIKey)
				if !bytes.Equal(cleaned, data) {
					frame = nativeResponsesReplaceData(frame, cleaned)
				}
			}
			if nativeResponsesProgress(event, root) {
				watchdog.progress()
				value := time.Since(started).Milliseconds()
				if result.Attempt.TTFTMS == nil {
					first := value
					result.Attempt.TTFTMS = &first
					evidence.OutputFirstMS = &first
				}
				evidence.OutputLastMS = &value
				evidence.OutputEvents++
			}
		} else {
			if nativeResponsesKnownResponseEvent(event) {
				fail(nativeResponsesInvalidEnvelope(), "stream")
				return
			}
			// Unknown, including non-JSON extension events, remain opaque. A
			// terminal event must carry its native JSON envelope to be trusted.
		}
		if terminal {
			evidence.TerminalReceived = true
			evidence.AllChoicesFinished = terminalFailure == nil
		}
		if !write(frame, true, visibleText) {
			return
		}
		if largeFrame {
			admission.Observe(ctx, 0, 0)
		}
		if terminal {
			evidence.CompletionForwarded = true
			if terminalFailure != nil {
				fail(terminalFailure, "stream")
				return
			}
			result.Attempt.Status = "success"
			return
		}
		if readErr != nil {
			fail(streamReadError(attemptCtx, protocolError("upstream_missing_terminal", "upstream native stream ended before a terminal event")), "stream")
			return
		}
	}
}

func nativeResponsesString(raw json.RawMessage) string {
	var value string
	_ = json.Unmarshal(raw, &value)
	return value
}

func nativeResponsesInvalidEnvelope() error {
	return protocolError("upstream_invalid_response", "upstream returned an invalid native response envelope")
}

// Only the envelope is checked. Native output/input items and extension fields
// remain opaque so future tool, reasoning and compaction types pass unchanged.
func nativeResponsesValidID(raw json.RawMessage) bool {
	id := nativeResponsesString(raw)
	if len(id) == 0 || len(id) > 256 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func nativeResponsesOptionalObject(root map[string]json.RawMessage, expected string) bool {
	raw, exists := root["object"]
	return !exists || nativeResponsesString(raw) == expected
}

func nativeResponsesValidateResponse(root map[string]json.RawMessage) error {
	if !nativeResponsesValidID(root["id"]) || !nativeResponsesOptionalObject(root, "response") {
		return nativeResponsesInvalidEnvelope()
	}
	switch nativeResponsesString(root["status"]) {
	case "completed", "failed", "incomplete", "in_progress", "queued", "cancelled":
		return nil
	default:
		return nativeResponsesInvalidEnvelope()
	}
}

func nativeResponsesKnownResponseEvent(event string) bool {
	switch event {
	case "response.created", "response.completed", "response.failed", "response.incomplete", "response.in_progress", "response.queued":
		return true
	default:
		return false
	}
}

func nativeResponsesEventStatusMatches(event, status string) bool {
	if event == "response.created" {
		return status == "in_progress" || status == "queued" || status == "completed"
	}
	return status == strings.TrimPrefix(event, "response.")
}

func nativeResponsesJSONArray(raw json.RawMessage) bool {
	var items []json.RawMessage
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && trimmed[0] == '[' && json.Unmarshal(raw, &items) == nil
}

func nativeResponsesValidateList(root map[string]json.RawMessage) error {
	if !nativeResponsesOptionalObject(root, "list") || !nativeResponsesJSONArray(root["data"]) {
		return nativeResponsesInvalidEnvelope()
	}
	if raw, exists := root["has_more"]; exists {
		var more bool
		if json.Unmarshal(raw, &more) != nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return nativeResponsesInvalidEnvelope()
		}
	}
	return nil
}

func nativeResponsesValidateEnvelope(method, resource string, root map[string]json.RawMessage) error {
	parts := strings.Split(strings.Trim(resource, "/"), "/")
	if len(parts) == 0 {
		return nativeResponsesInvalidEnvelope()
	}
	if method == http.MethodDelete {
		var deleted bool
		if !nativeResponsesValidID(root["id"]) || json.Unmarshal(root["deleted"], &deleted) != nil || !deleted {
			return nativeResponsesInvalidEnvelope()
		}
		expected := "response.deleted"
		if parts[0] == "conversations" {
			expected = "conversation.deleted"
			if len(parts) == 4 && parts[2] == "items" {
				expected = "conversation.item.deleted"
			}
		}
		if !nativeResponsesOptionalObject(root, expected) {
			return nativeResponsesInvalidEnvelope()
		}
		return nil
	}
	if parts[0] == "responses" {
		if len(parts) == 2 && parts[1] == "compact" {
			if !nativeResponsesValidID(root["id"]) || !nativeResponsesOptionalObject(root, "response.compaction") || !nativeResponsesJSONArray(root["output"]) {
				return nativeResponsesInvalidEnvelope()
			}
			return nil
		}
		if len(parts) == 2 && parts[1] == "input_tokens" {
			var count int64
			raw := bytes.TrimSpace(root["input_tokens"])
			if len(raw) == 0 || bytes.Equal(raw, []byte("null")) || json.Unmarshal(raw, &count) != nil || count < 0 || !nativeResponsesOptionalObject(root, "response.input_tokens") {
				return nativeResponsesInvalidEnvelope()
			}
			return nil
		}
		if len(parts) == 3 && parts[2] == "input_items" {
			return nativeResponsesValidateList(root)
		}
		if len(parts) == 1 || len(parts) == 2 || (len(parts) == 3 && parts[2] == "cancel") {
			return nativeResponsesValidateResponse(root)
		}
	}
	if parts[0] == "conversations" {
		if len(parts) == 3 && parts[2] == "items" {
			return nativeResponsesValidateList(root)
		}
		if len(parts) == 4 && parts[2] == "items" {
			if !nativeResponsesValidID(root["id"]) || nativeResponsesString(root["type"]) == "" {
				return nativeResponsesInvalidEnvelope()
			}
			return nil
		}
		if len(parts) == 1 || len(parts) == 2 {
			if !nativeResponsesValidID(root["id"]) || !nativeResponsesOptionalObject(root, "conversation") {
				return nativeResponsesInvalidEnvelope()
			}
			return nil
		}
	}
	return nativeResponsesInvalidEnvelope()
}

func nativeResponsesUsage(root map[string]json.RawMessage) Usage {
	u := Usage{Quality: "unknown"}
	var wire struct {
		Input        *int64 `json:"input_tokens"`
		Output       *int64 `json:"output_tokens"`
		InputDetails struct {
			Cached     *int64          `json:"cached_tokens"`
			CacheWrite *int64          `json:"cache_write_tokens"`
			Audio      json.RawMessage `json:"audio_tokens"`
		} `json:"input_tokens_details"`
		Details struct {
			Reasoning *int64 `json:"reasoning_tokens"`
		} `json:"output_tokens_details"`
	}
	if json.Unmarshal(root["usage"], &wire) == nil {
		if wire.Input != nil && *wire.Input >= 0 {
			u.InputTokens = wire.Input
		}
		if wire.Output != nil && *wire.Output >= 0 {
			u.OutputTokens = wire.Output
		}
		if wire.Details.Reasoning != nil && *wire.Details.Reasoning >= 0 {
			u.ReasoningTokens = wire.Details.Reasoning
		}
		if u.InputTokens != nil || u.OutputTokens != nil || u.ReasoningTokens != nil {
			u.Quality = "real"
			u.CachedInputTokens = nonNegativeTokens(wire.InputDetails.Cached)
			u.CacheWriteTokens = nonNegativeTokens(wire.InputDetails.CacheWrite)
			u.AudioInputTokens = nonNegativeJSONInt64(wire.InputDetails.Audio)
			u.ServiceTier = rawJSONString(root["service_tier"])
			u.Raw = boundedUsageRaw(root["usage"])
		}
	}
	return u
}

func nativeResponsesTerminalError(status string, root map[string]json.RawMessage) error {
	if status == "incomplete" {
		return protocolError("upstream_incomplete_response", "upstream native response is incomplete")
	}
	if status == "failed" || hasProviderError(root["error"]) || nativeResponsesString(root["type"]) == "error" {
		return protocolError("upstream_provider_error", "upstream native response failed")
	}
	return nil
}

func nativeResponsesProgress(event string, root map[string]json.RawMessage) bool {
	if event == "response.output_item.added" || event == "response.output_item.done" || event == "response.content_part.added" || event == "response.content_part.done" {
		return true
	}
	if strings.HasSuffix(event, ".delta") {
		value := bytes.TrimSpace(root["delta"])
		return len(value) != 0 && !bytes.Equal(value, []byte(`""`)) && !bytes.Equal(value, []byte(`null`)) && !bytes.Equal(value, []byte(`{}`))
	}
	// Tool execution may spend a long time without a text delta. These native
	// phase changes are meaningful work, while created/queued metadata is not.
	for _, prefix := range []string{"response.web_search_call.", "response.file_search_call.", "response.code_interpreter_call.", "response.image_generation_call.", "response.mcp_call.", "response.mcp_list_tools."} {
		if strings.HasPrefix(event, prefix) {
			return true
		}
	}
	return false
}

// The bounded reader recognizes LF, CRLF and CR without normalizing bytes.
// A partial oversized event is never forwarded.
func readNativeResponsesFrame(reader *bufio.Reader, limit int) ([]byte, error) {
	frame := make([]byte, 0, 1024)
	lineBytes := 0
	for {
		b, err := reader.ReadByte()
		if err != nil {
			return frame, err
		}
		frame = append(frame, b)
		if len(frame) > limit {
			return nil, protocolError("upstream_event_too_large", "upstream native SSE event exceeds size limit")
		}
		if b != '\n' && b != '\r' {
			lineBytes++
			continue
		}
		if b == '\r' {
			if next, _ := reader.Peek(1); len(next) == 1 && next[0] == '\n' {
				_, _ = reader.ReadByte()
				frame = append(frame, '\n')
				if len(frame) > limit {
					return nil, protocolError("upstream_event_too_large", "upstream native SSE event exceeds size limit")
				}
			}
		}
		if lineBytes == 0 {
			return frame, nil
		}
		lineBytes = 0
	}
}

type nativeResponsesLine struct{ start, contentEnd, end int }

func nativeResponsesLines(frame []byte) []nativeResponsesLine {
	var lines []nativeResponsesLine
	for start := 0; start < len(frame); {
		end := start
		for end < len(frame) && frame[end] != '\r' && frame[end] != '\n' {
			end++
		}
		contentEnd := end
		if end < len(frame) {
			if frame[end] == '\r' && end+1 < len(frame) && frame[end+1] == '\n' {
				end++
			}
			end++
		}
		lines = append(lines, nativeResponsesLine{start, contentEnd, end})
		start = end
	}
	return lines
}

func nativeResponsesFrameData(frame []byte) ([]byte, string) {
	var data []byte
	event := ""
	for _, span := range nativeResponsesLines(frame) {
		line := frame[span.start:span.contentEnd]
		name, value, found := bytes.Cut(line, []byte(":"))
		if !found {
			value = nil
		}
		value = bytes.TrimPrefix(value, []byte(" "))
		switch string(name) {
		case "data":
			data = append(data, value...)
			data = append(data, '\n')
		case "event":
			event = string(value)
		}
	}
	return bytes.TrimSuffix(data, []byte("\n")), event
}

func nativeResponsesReplaceData(frame, data []byte) []byte {
	var out []byte
	written := false
	for _, span := range nativeResponsesLines(frame) {
		line := frame[span.start:span.contentEnd]
		name, _, _ := bytes.Cut(line, []byte(":"))
		if bytes.Equal(name, []byte("data")) {
			if !written {
				out = append(out, "data: "...)
				out = append(out, data...)
				out = append(out, frame[span.contentEnd:span.end]...)
				written = true
			}
			continue
		}
		out = append(out, frame[span.start:span.end]...)
	}
	return out
}

// Patch only standard error-message values. The decoder's offsets let us keep
// every other byte, including encrypted reasoning and unknown output items.
func nativeResponsesSanitizeErrors(raw []byte, secret string) []byte {
	return nativeResponsesPatchObject(raw, secret, false)
}

func nativeResponsesPatchObject(raw []byte, secret string, errorObject bool) []byte {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return raw
	}
	var out []byte
	copied := 0
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return raw
		}
		key, _ := keyToken.(string)
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return raw
		}
		end := int(decoder.InputOffset())
		start := end - len(value)
		replacement := []byte(value)
		if key == "response" {
			replacement = nativeResponsesPatchObject(value, secret, false)
		}
		if key == "error" {
			replacement = nativeResponsesPatchObject(value, secret, true)
			var message string
			if json.Unmarshal(value, &message) == nil {
				cleaned := sanitizeProviderErrorMessage(message, secret)
				if cleaned == "" {
					cleaned = "upstream native response failed"
				}
				if cleaned != message {
					replacement, _ = json.Marshal(cleaned)
				}
			}
		}
		if (errorObject && (key == "message" || key == "error_description" || key == "error_message")) || (!errorObject && key == "message") {
			var message string
			if json.Unmarshal(value, &message) == nil {
				cleaned := sanitizeProviderErrorMessage(message, secret)
				if cleaned == "" {
					cleaned = "upstream native response failed"
				}
				if cleaned != message {
					replacement, _ = json.Marshal(cleaned)
				}
			}
		}
		if !bytes.Equal(replacement, value) {
			out = append(out, raw[copied:start]...)
			out = append(out, replacement...)
			copied = end
		}
	}
	if out == nil {
		return raw
	}
	return append(out, raw[copied:]...)
}

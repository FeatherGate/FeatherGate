package app

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
)

// Diagnostic state is intentionally independent of translated content, tool
// arguments, and native replay state. Provider-controlled indices and strings
// cannot make the stored evidence grow without a bound.
const maxDiagnosticChoices = 128

type streamDiagnosticState struct {
	expectedChoices  int
	inferChoices     bool
	uncertain        bool
	seen             map[int]bool
	finishReasons    map[int]string
	usageReceived    bool
	terminalReceived bool
}

func newStreamDiagnosticState(expected int) streamDiagnosticState {
	return streamDiagnosticState{expectedChoices: expected}
}

func openAIExpectedChoices(raw map[string]json.RawMessage) int {
	n, exists := raw["n"]
	if !exists {
		return 1
	}
	var count int
	if json.Unmarshal(n, &count) != nil || count < 1 || count > maxDiagnosticChoices {
		return 0
	}
	return count
}

func (s *streamDiagnosticState) observeChoice(index int, reason string) {
	if index < 0 || index >= maxDiagnosticChoices {
		s.uncertain = true
		return
	}
	if s.seen == nil {
		s.seen = make(map[int]bool)
	}
	s.seen[index] = true
	if s.inferChoices && index >= s.expectedChoices {
		s.expectedChoices = index + 1
	} else if !s.inferChoices && index >= s.expectedChoices {
		s.uncertain = true
	}
	if reason == "" {
		if _, finished := s.finishReasons[index]; finished {
			s.uncertain = true
		}
		return
	}
	normalized := normalizeDiagnosticFinish(reason)
	if normalized == "unknown" {
		s.uncertain = true
	}
	if s.finishReasons == nil {
		s.finishReasons = make(map[int]string)
	}
	if previous, finished := s.finishReasons[index]; finished && previous != normalized {
		s.uncertain = true
	}
	s.finishReasons[index] = normalized
}

func (s *streamDiagnosticState) observeOpenAIChoices(choices []json.RawMessage) {
	seenEvent := make(map[int]bool)
	for _, raw := range choices {
		var choice struct {
			Index        *int    `json:"index"`
			FinishReason *string `json:"finish_reason"`
		}
		if json.Unmarshal(raw, &choice) != nil || choice.Index == nil {
			s.uncertain = true
			continue
		}
		index := *choice.Index
		if index < 0 || index >= maxDiagnosticChoices {
			s.uncertain = true
			continue
		}
		if seenEvent[index] {
			s.uncertain = true
		}
		seenEvent[index] = true
		reason := ""
		if choice.FinishReason != nil {
			reason = *choice.FinishReason
		}
		s.observeChoice(index, reason)
	}
}

func (s *streamDiagnosticState) observeUsage(u Usage) {
	if u.InputTokens != nil || u.OutputTokens != nil || u.ReasoningTokens != nil {
		s.usageReceived = true
	}
}

func (s *streamDiagnosticState) snapshot() StreamEvidence {
	evidence := StreamEvidence{
		ExpectedChoices:  s.expectedChoices,
		UsageReceived:    s.usageReceived,
		TerminalReceived: s.terminalReceived,
	}
	if len(s.finishReasons) > 0 {
		evidence.FinishReasons = make(map[int]string, len(s.finishReasons))
		for index, reason := range s.finishReasons {
			evidence.FinishReasons[index] = reason
		}
	}
	if s.uncertain || s.expectedChoices < 1 || s.expectedChoices > maxDiagnosticChoices || len(s.seen) != s.expectedChoices {
		return evidence
	}
	for index := 0; index < s.expectedChoices; index++ {
		reason, finished := s.finishReasons[index]
		if !finished || reason == "unknown" {
			return evidence
		}
	}
	evidence.AllChoicesFinished = true
	return evidence
}

func normalizeDiagnosticFinish(reason string) string {
	switch strings.ToLower(reason) {
	case "stop", "end_turn", "stop_sequence":
		return "stop"
	case "length", "max_tokens", "model_context_window_exceeded":
		return "length"
	case "tool_calls", "function_call", "tool_use":
		return "tool_calls"
	case "content_filter", "safety", "recitation", "language", "blocklist", "prohibited_content", "spii", "image_safety":
		return "content_filter"
	case "refusal":
		return "refusal"
	case "pause_turn":
		return "pause_turn"
	default:
		return "unknown"
	}
}

// Every call site supplies a static message; raw JSON parse errors and provider
// strings must never become this error's message or code.
type protocolDiagnosticError struct {
	code    string
	message string
	cause   error
}

func (e *protocolDiagnosticError) Error() string { return e.message }
func (e *protocolDiagnosticError) Unwrap() error { return e.cause }

func protocolError(code, message string) error {
	return &protocolDiagnosticError{code: code, message: message}
}

func missingStreamTerminal(protocol string) error {
	message := "upstream stream ended before its completion marker"
	switch protocol {
	case ProtocolOpenAI:
		message = "openai stream ended before [DONE]"
	case ProtocolAnthropic:
		message = "anthropic stream ended before message_stop"
	}
	return &protocolDiagnosticError{code: "upstream_missing_terminal", message: message, cause: io.EOF}
}

// Inspect only the envelope before decoding translated response fields. An
// explicit provider error takes priority even when other response fields have
// an invalid shape or misleadingly contain valid output.
func explicitProviderResponseError(protocol string, raw []byte, secret string) error {
	if !hasStreamErrorEnvelope(raw) {
		return nil
	}
	return newProviderStreamError(protocol, raw, secret, true)
}

// Streaming decoders which already unpack these fields can check them
// directly to avoid decoding normal events twice.
func hasStreamErrorEnvelope(raw []byte) bool {
	var envelope struct {
		Error json.RawMessage `json:"error"`
		Type  json.RawMessage `json:"type"`
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return false
	}
	return providerErrorEnvelope(envelope.Error, envelope.Type)
}

func providerErrorEnvelope(rawError, rawType json.RawMessage) bool {
	if hasProviderError(rawError) {
		return true
	}
	var responseType string
	return len(rawType) != 0 && json.Unmarshal(rawType, &responseType) == nil && responseType == "error"
}

func hasProviderError(raw json.RawMessage) bool {
	return len(bytes.TrimSpace(raw)) > 0 && !bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func normalizeProviderErrorCode(code string) string {
	switch strings.ToLower(code) {
	case "invalid_request_error", "authentication_error", "permission_error", "not_found_error", "rate_limit_error", "overloaded_error", "api_error", "server_error", "internal_server_error",
		"invalid_api_key", "incorrect_api_key", "insufficient_quota", "rate_limit_exceeded", "context_length_exceeded", "model_not_found", "unsupported_parameter", "invalid_parameter", "invalid_value", "content_policy_violation", "content_filter",
		"invalid_request", "invalid_argument", "permission_denied", "unauthenticated", "not_found", "resource_exhausted", "failed_precondition", "out_of_range", "unimplemented", "internal", "unavailable", "deadline_exceeded", "aborted", "cancelled", "unknown",
		"400", "401", "402", "403", "404", "408", "409", "413", "422", "429", "499", "500", "501", "502", "503", "504":
		return strings.ToLower(code)
	default:
		return "unknown"
	}
}

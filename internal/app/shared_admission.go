package app

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/FeatherGate/FeatherGate/internal/admission"
)

func memoryLimitError() *APIError {
	return &APIError{Status: 413, Type: "invalid_request_error", Code: "request_too_complex", Message: "request exceeds the gateway resource budget"}
}
func memoryError(err error) error {
	switch {
	case errors.Is(err, admission.ErrTooLarge):
		return memoryLimitError()
	case errors.Is(err, admission.ErrInvalidJSON):
		return &APIError{Status: 400, Type: "invalid_request_error", Code: "invalid_json", Message: "request body is not valid JSON"}
	case errors.Is(err, admission.ErrBusy):
		return &APIError{Status: 503, Type: "server_error", Code: "request_capacity_unavailable", Message: "request processing capacity is temporarily unavailable; retry shortly"}
	case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
		return &APIError{Status: 408, Type: "invalid_request_error", Code: "request_canceled", Message: "request was canceled while waiting for processing capacity"}
	}
	return err
}
func writeMemoryError(w http.ResponseWriter, err error) {
	err = memoryError(err)
	var api *APIError
	if errors.As(err, &api) && api.Status == 503 {
		w.Header().Set("Retry-After", "1")
	}
	writeAPIError(w, err)
}

func admitJSON(ctx context.Context, t *admission.Ticket, raw []byte, kind admission.Kind, extra int64) (admission.Plan, error) {
	estimate, err := admission.EstimateJSON(raw, kind, extra)
	if err != nil {
		return admission.Plan{}, memoryError(err)
	}
	return estimate.Execute, t.Update(ctx, admission.Decode, estimate.Decode)
}

// Estimate what is still retained after normalization. Media, tool state,
// fallback frames and saved content have distinct lifetimes. All routes
// share one ticket, including any retries or synthesized responses.
func admitChatExecution(ctx context.Context, t *admission.Ticket, req ChatRequest, plan admission.Plan, save, playground bool, routes []Route) error {
	plain := 0
	toolHistory := false
	for i := range req.Messages {
		toolHistory = toolHistory || req.Messages[i].hasToolHistory()
		if _, ok := req.Messages[i].plainText(); ok {
			plain++
		}
	}
	plan = plan.CompactText(plain)
	if req.RequiresImageOutput {
		plan.Growth += admission.ImageWorkspace
	}
	if req.Stream {
		plan.Growth += 256 << 10 // buffered event reader, current event and encoding
		if len(routes) > 1 {
			plan.Growth += 256 << 10
		}
		// OpenAI forwards tool arguments one frame at a time. Keep the
		// cross-frame allowance if any fallback could buffer them.
		onlyOpenAI := len(routes) > 0
		for i := range routes {
			protocol := routes[i].ProviderProtocol
			if protocol != ProtocolOpenAI {
				onlyOpenAI = false
			}
			if protocol == ProtocolGemini {
				plan.Growth += 4 * admission.MiB // signed parts can survive until finish
				break
			}
		}
		if !onlyOpenAI && (len(req.Tools) != 0 || toolHistory || hasSemanticValue(req.ToolChoice)) {
			plan.Growth += 2 * admission.MiB
		}
	} else {
		plan.Growth += admission.ResponsePlan().Growth
	}
	if req.RequiresImage || req.RequiresAudio {
		plan.Growth += plan.Held
	}
	if save {
		plan.Growth += 2 * contentLogLimit
	}
	if playground {
		plan.Growth += 2 * playgroundPreviewBytes
	}
	return t.Update(ctx, admission.Execute, plan)
}

// Check replacement names before reserving the request. Keep an eligible
// fallback if an exceptionally long discovery result would overflow the replay.
func transcriptionReplayRoutes(req ChatRequest, routes []Route) ([]Route, error) {
	if req.transcription == nil {
		return routes, nil
	}
	eligible := filterRoutes(routes, req)
	if len(eligible) == 0 {
		return routes, nil
	}
	valid := eligible[:0]
	for _, route := range eligible {
		if _, err := req.transcription.replaySize(route.UpstreamModel); err == nil {
			valid = append(valid, route)
		}
	}
	if len(valid) == 0 {
		return nil, memoryLimitError()
	}
	if len(valid) == len(eligible) {
		return routes, nil
	}
	return valid, nil
}

type preparedRequest struct {
	ticket    *admission.Ticket
	request   ChatRequest
	execution admission.Plan
}

// Upload and validation always precede database reservation. Keep the raw
// buffer local so only what the adapter and retry paths need stays live.
func (s *Server) preparePublicRequest(w http.ResponseWriter, r *http.Request, endpoint string, policy *KeyReasoningPolicy) (preparedRequest, bool) {
	var boundary string
	var ok bool
	if endpoint == transcriptionEndpoint {
		boundary, ok = transcriptionBoundary(w, r)
		if !ok {
			return preparedRequest{}, false
		}
	} else if ct := r.Header.Get("Content-Type"); ct != "" && !strings.HasPrefix(strings.ToLower(ct), "application/json") {
		writeAPIError(w, &APIError{Status: 415, Type: "invalid_request_error", Code: "unsupported_media_type", Message: "Content-Type must be application/json"})
		return preparedRequest{}, false
	}

	limit, kind := maxPublicChatRequestBytes, admission.Chat
	switch endpoint {
	case "/v1/images/generations":
		limit, kind = maxImageGenerationRequestBytes, admission.Images
	case transcriptionEndpoint:
		limit = 32 << 20
	case decisionsEndpoint:
		kind = admission.Decisions
	}
	raw, ticket, ok := s.readPublicUpload(w, r, limit)
	if !ok {
		return preparedRequest{}, false
	}
	result := preparedRequest{ticket: ticket}
	var err error
	if endpoint == transcriptionEndpoint {
		estimate := admission.Multipart(raw)
		result.execution = estimate.Execute
		err = ticket.Update(r.Context(), admission.Decode, estimate.Decode)
	} else {
		result.execution, err = admitJSON(r.Context(), ticket, raw, kind, 0)
	}
	if err != nil {
		var api *APIError
		if (kind == admission.Images || kind == admission.Decisions) && errors.As(err, &api) && api.Code == "invalid_json" {
			err = decisionsError("invalid_json", "request body must be a JSON object")
		}
		ticket.Release()
		writeMemoryError(w, err)
		return preparedRequest{}, false
	}
	switch endpoint {
	case transcriptionEndpoint:
		result.request, err = parseTranscription(raw, boundary)
	case decisionsEndpoint:
		result.request, err = parseDecisionsRequest(raw)
	case "/v1/images/generations":
		result.request, err = validateImageGenerationRequest(raw)
	default:
		result.request, err = decodeChatRequestWithPolicy(raw, policy)
		removeRawMessages(result.request.Raw)
	}
	if err != nil {
		ticket.Release()
		writeAPIError(w, err)
		return preparedRequest{}, false
	}
	return result, true
}

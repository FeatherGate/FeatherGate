package app

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/FeatherGate/FeatherGate/internal/admission"
)

// The gateway enforces this wire limit independently of proxy settings.
// Admission also accounts for JSON structure, tool schemas and media.
const maxPublicChatRequestBytes int64 = 64 << 20

func bearerToken(r *http.Request) (string, error) {
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(h, "Bearer ") {
		return "", errors.New("missing bearer token")
	}
	v := strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
	if v == "" || !strings.HasPrefix(v, "sk-gw-") {
		return "", errors.New("invalid bearer token")
	}
	return v, nil
}
func (s *Server) downstreamAuth(w http.ResponseWriter, r *http.Request) (DownstreamKey, bool) {
	token, err := bearerToken(r)
	if err != nil {
		writeAPIError(w, &APIError{Status: 401, Type: "authentication_error", Code: "invalid_api_key", Message: "invalid API key"})
		return DownstreamKey{}, false
	}
	k, err := s.store.AuthenticateKey(r.Context(), token)
	if err != nil {
		writeAPIError(w, &APIError{Status: 401, Type: "authentication_error", Code: "invalid_api_key", Message: "invalid API key"})
		return DownstreamKey{}, false
	}
	return k, true
}

func (s *Server) publicModels(w http.ResponseWriter, r *http.Request) {
	k, ok := s.downstreamAuth(w, r)
	if !ok {
		return
	}
	models, err := s.store.PublicModelCatalog(r.Context(), k)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	data := make([]map[string]any, 0, len(models))
	now := time.Now().Unix()
	for _, m := range models {
		item := map[string]any{
			"id": m.ID, "object": "model", "created": now, "owned_by": "ai-gateway",
			"context_window": m.ContextWindow, "max_output_tokens": m.MaxOutputTokens,
			"supported_reasoning_efforts": m.SupportedReasoningEfforts,
			"reasoning_effort_map":        m.ReasoningEffortMap, "capabilities": m.Capabilities,
		}
		outputs := []string{}
		if m.Capabilities.OutputText == CapabilitySupported {
			outputs = append(outputs, "text")
		}
		if m.Capabilities.OutputImage == CapabilitySupported {
			// Image-capable aliases expose the Images API as their primary runner.
			// OMP discovery uses an image-only list to select that runner; the full
			// capabilities object retains optional accompanying text support.
			outputs = []string{"image"}
			item["supported_endpoints"] = []string{"/v1/chat/completions", "/v1/images/generations"}
		}
		if len(outputs) > 0 {
			item["output_modalities"] = outputs
		}
		if _, routes, resolveErr := s.store.ResolveModel(r.Context(), m.ID); resolveErr == nil {
			var responses, transcriptions, decisions bool
			for _, route := range routes {
				if !nativeRouteEligible(route) {
					continue
				}
				endpoints := s.nativeRouteEndpoints(r.Context(), route)
				responses = responses || endpoints["responses"]
				transcriptions = transcriptions || endpoints["audio/transcriptions"] || transcriptionModel(route)
				decisions = decisions || endpoints["decisions"]
			}
			endpoints, _ := item["supported_endpoints"].([]string)
			if responses {
				if len(endpoints) == 0 && !transcriptions && !decisions {
					endpoints = []string{"/v1/chat/completions"}
				}
				endpoints = append(endpoints, "/v1/responses")
			}
			if transcriptions {
				endpoints = append(endpoints, transcriptionEndpoint)
			}
			if decisions {
				endpoints = append(endpoints, decisionsEndpoint)
			}
			if len(endpoints) > 0 {
				item["supported_endpoints"] = endpoints
			}
		}
		data = append(data, item)
	}
	writeJSON(w, 200, map[string]any{"object": "list", "data": data})
}

func (s *Server) chatCompletions(w http.ResponseWriter, r *http.Request) {
	s.publicCompletion(w, r, "/v1/chat/completions")
}

func (s *Server) imageGenerations(w http.ResponseWriter, r *http.Request) {
	s.publicCompletion(w, r, "/v1/images/generations")
}

// All four endpoints use the same key ACL, request reservation, fallback,
// cancellation, accounting, and final logging path.
func (s *Server) publicCompletion(w http.ResponseWriter, r *http.Request, endpoint string) {
	imageAPI := endpoint == "/v1/images/generations"
	audioAPI := endpoint == transcriptionEndpoint
	decisionsAPI := endpoint == decisionsEndpoint
	started := time.Now()
	requestID := newRequestID()
	w.Header().Set("X-Request-ID", requestID)
	w = &responseStateWriter{ResponseWriter: w}
	k, ok := s.downstreamAuth(w, r)
	if !ok {
		return
	}
	prepared, ok := s.preparePublicRequest(w, r, endpoint, &k.ReasoningPolicy)
	if !ok {
		return
	}
	defer prepared.ticket.Release()
	r = r.WithContext(prepared.ticket.Bind(r.Context()))
	req := prepared.request
	if !KeyAllowsModel(k, req.Model) {
		writeAPIError(w, &APIError{Status: 403, Type: "permission_error", Code: "model_not_allowed", Message: "API key is not allowed to use this model"})
		return
	}
	groupID, routes, err := s.store.ResolveModel(r.Context(), req.Model)
	if errors.Is(err, sql.ErrNoRows) {
		writeAPIError(w, &APIError{Status: 404, Type: "invalid_request_error", Code: "model_not_found", Message: "model not found"})
		return
	}
	if err != nil {
		writeAPIError(w, err)
		return
	}

	if endpoint == "/v1/chat/completions" {
		err = admitChatExecution(r.Context(), prepared.ticket, req, prepared.execution, k.SaveContent, false, routes)
	} else {
		err = prepared.ticket.Update(r.Context(), admission.Execute, prepared.execution)
	}
	if err != nil {
		writeMemoryError(w, err)
		return
	}
	routes, err = transcriptionReplayRoutes(req, routes)
	if err != nil {
		writeMemoryError(w, err)
		return
	}
	if err := s.store.ReserveRequest(r.Context(), k, req.Model, requestID, started); err != nil {
		writeAPIError(w, err)
		return
	}
	defer s.store.EndRequest(requestID)
	var savedPrompt []byte
	if k.SaveContent {
		if audioAPI {
			savedPrompt = req.transcription.placeholder()
		} else if decisionsAPI {
			savedPrompt = redactedDecisionsPromptJSON(req.Raw)
		} else {
			savedPrompt = redactedPromptJSON(req)
		}
		// Keep just enough to preserve the existing UTF-8 cut and truncated flag.
		if len(savedPrompt) > contentLogLimit+1 {
			savedPrompt = bytes.Clone(savedPrompt[:contentLogLimit+1])
		}
	}
	var reasoningAudit *ReasoningRequestAudit
	if !audioAPI && !decisionsAPI {
		req, reasoningAudit = applyKeyReasoningPolicy(req, k.ReasoningPolicy)
	}
	record := RequestRecord{ID: requestID, KeyID: k.ID, KeyName: k.Name, ClientModel: req.Model, GroupID: groupID, StartedAt: started, PromptJSON: savedPrompt, SaveContent: k.SaveContent, TPSQuality: "unknown", Usage: Usage{Quality: "unknown"}}
	if !imageAPI {
		record.Telemetry = &requestTelemetry{endpoint: endpoint, deliveryMode: "nonstream"}
		if endpoint == "/v1/chat/completions" && plainTextProbeEligible(req) {
			record.Telemetry.textProbeEligible = true
			record.Telemetry.probeRoutes = routes
		}
	}
	record.Reasoning = reasoningAudit
	if k.SaveContent && k.ContentRetentionDays != nil {
		v := s.store.retentionDate(started, *k.ContentRetentionDays)
		record.ContentExpiresAt = &v
	}
	if req.Stream && !imageAPI {
		s.handleStreamingChat(w, r, req, routes, &record)
		return
	}
	result, attempts, execErr := s.gateway.ExecuteNonStream(r.Context(), req, routes)
	record.Attempts = attempts
	record.FallbackCount = max(0, len(attempts)-1)
	record.DurationMS = time.Since(started).Milliseconds()
	if execErr != nil {
		record.Success = false
		record.FinalError = safeClientError(execErr)
		if r.Context().Err() == nil {
			writeAPIError(w, execErr)
		}
		record.HTTPStatus = w.(*responseStateWriter).status
		s.finishRequest(r.Context(), record)
		return
	}
	record.ActualRoute = &result.route
	record.Success = true
	record.HTTPStatus = 200
	if audioAPI || decisionsAPI {
		record.HTTPStatus = result.attempt.HTTPStatus
	}
	record.Usage = result.usage
	record.CostNano = ComputeCost(result.route, result.usage)
	record.ResponseText = publicRetention(k.SaveContent).captured(result.text)
	if imageAPI {
		result.payload = imageGenerationResponse(result.images, result.usage)
	}
	record.TPSQuality = "approximate"
	if result.usage.OutputTokens != nil && record.DurationMS > 0 {
		v := float64(*result.usage.OutputTokens) / float64(record.DurationMS) * 1000
		record.TPS = &v
	}
	w.Header().Set("Cache-Control", "no-store")
	if audioAPI || decisionsAPI {
		// A nil entry also suppresses net/http content sniffing when absent upstream.
		w.Header()["Content-Type"] = result.contentType
	} else {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
	}
	if r.Context().Err() != nil {
		execErr = r.Context().Err()
	} else {
		w.WriteHeader(record.HTTPStatus)
		_, execErr = w.Write(result.payload)
		if execErr == nil {
			execErr = http.NewResponseController(w).Flush()
		}
	}
	if execErr != nil {
		execErr = failAttempt(&record.Attempts[len(record.Attempts)-1], r.Context(), nil, execErr, "downstream_write")
		record.Success, record.FinalError = false, safeClientError(execErr)
		finalizeDiagnostics(record.Attempts, execErr)
	}
	record.HTTPStatus = w.(*responseStateWriter).status
	record.DurationMS = time.Since(started).Milliseconds()
	s.finishRequest(r.Context(), record)
}

func (s *Server) handleStreamingChat(w http.ResponseWriter, r *http.Request, req ChatRequest, routes []Route, record *RequestRecord) {
	streamStarted := time.Now()
	streamCtx, cancel := context.WithCancel(r.Context())
	defer cancel()
	streamWriter := newSSEKeepAliveWriter(streamCtx, r.Context(), cancel, w, s.sseKeepAliveInterval)
	defer streamWriter.Close()
	var deliveryTiming streamDeliveryTiming
	route, usage, text, ttft, attempts, execErr := s.gateway.executeStream(streamCtx, streamWriter, req, routes, &deliveryTiming, publicRetention(record.SaveContent))
	streamWriter.Close()
	committed, downstreamErr := streamWriter.state()
	var execDiagnostic *diagnosticError
	if downstreamErr != nil && (execErr == nil || !deliveryTiming.chatStarted || (errors.As(execErr, &execDiagnostic) && execDiagnostic.source == "downstream")) {
		execErr = classifyDiagnostic(streamCtx, nil, downstreamErr, "downstream_write")
		if len(attempts) > 0 {
			execErr = failAttempt(&attempts[len(attempts)-1], streamCtx, nil, downstreamErr, "downstream_write")
		}
		finalizeDiagnostics(attempts, execErr)
	}
	record.Attempts = attempts
	record.FallbackCount = max(0, len(attempts)-1)
	record.DurationMS = time.Since(record.StartedAt).Milliseconds()
	record.ActualRoute = route
	record.Usage = usage
	record.ResponseText = text
	record.TTFTMS = ttft
	if ttft != nil {
		// Include authentication, validation and route resolution in public TTFT.
		v := *ttft + max(int64(0), streamStarted.Sub(record.StartedAt).Milliseconds())
		record.TTFTMS = &v
	}
	if route != nil {
		record.CostNano = ComputeCost(*route, usage)
	}
	applyStreamingMetrics(record, usage, attempts, execErr == nil)
	if execErr == nil {
		record.Success = true
		record.HTTPStatus = 200
	} else {
		record.Success = false
		record.FinalError = safeClientError(execErr)
		if deliveryTiming.chatStarted {
			record.HTTPStatus = 200
		} else {
			record.HTTPStatus = apiStatus(execErr)
		}
	}
	if execErr != nil && !deliveryTiming.chatStarted {
		if streamCtx.Err() == nil {
			if committed {
				if err := writeSSEAPIError(streamWriter, execErr); err != nil {
					execErr = classifyDiagnostic(r.Context(), nil, err, "downstream_write")
					record.FinalError = safeClientError(execErr)
					if len(record.Attempts) > 0 {
						execErr = failAttempt(&record.Attempts[len(record.Attempts)-1], streamCtx, nil, execErr, "downstream_write")
						finalizeDiagnostics(record.Attempts, execErr)
					}
				}
			} else {
				writeAPIError(w, execErr)
			}
		}
	}
	if state, ok := w.(*responseStateWriter); ok {
		record.HTTPStatus = state.status
	}
	record.Telemetry.deliveryMode = "native_stream"
	if streamDeliveryMode(attempts) == "nonstream_synthesized" {
		record.Telemetry.deliveryMode = "nonstream_synthesized"
	}
	record.Telemetry.finishStream(record.StartedAt, deliveryTiming, committed, execErr)
	s.finishRequest(r.Context(), *record)
}

func apiStatus(err error) int {
	if api := timeoutAPIError(err); api != nil {
		return api.Status
	}
	return 500
}
func safeClientError(err error) string {
	var diagnostic *diagnosticError
	if errors.As(err, &diagnostic) {
		if timeoutStage(diagnostic.code, diagnostic.stage) != "" {
			return "upstream_timeout"
		}
		return diagnostic.code
	}
	var api *APIError
	if errors.As(err, &api) {
		return api.Code
	}
	if err != nil {
		return "upstream_error"
	}
	return ""
}

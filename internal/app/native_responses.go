package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/FeatherGate/FeatherGate/internal/admission"
)

var nativeObjectIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,255}$`)

func validNativeObjectID(id string) bool { return nativeObjectIDPattern.MatchString(id) }

func nativeRouteEligible(route Route) bool {
	return route.ProviderProtocol == ProtocolOpenAI && route.Enabled && route.Available && route.ProviderStatus == "ready" && route.ProviderAPIKey != ""
}

// Catalog advertising requires explicit endpoint evidence. Generic OpenAI
// compatibility alone is not proof that the upstream implements Responses.
func (s *Server) nativeRouteEndpoints(ctx context.Context, route Route) map[string]bool {
	var raw string
	if s.store.DB().QueryRowContext(ctx, "SELECT metadata_json FROM provider_models WHERE id=?", route.ProviderModelID).Scan(&raw) != nil {
		return nil
	}
	var metadata map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &metadata) != nil {
		return nil
	}
	var endpoints map[string]bool
	if json.Unmarshal(metadata["supported_endpoints"], &endpoints) != nil {
		var list []string
		if json.Unmarshal(metadata["supported_endpoints"], &list) != nil {
			return nil
		}
		endpoints = make(map[string]bool, len(list))
		for _, endpoint := range list {
			endpoints[endpoint] = true
		}
	}
	normalized := make(map[string]bool)
	for endpoint, enabled := range endpoints {
		if enabled {
			normalized[strings.TrimPrefix(strings.Trim(endpoint, "/"), "v1/")] = true
		}
	}
	return normalized
}

func (s *Server) registerNativeResponses() {
	s.apiMux.HandleFunc("POST /v1/responses", s.nativeResponses)
	s.apiMux.HandleFunc("GET /v1/responses", func(w http.ResponseWriter, r *http.Request) {
		closeIgnoredNativeBody(w, r)
		if _, ok := s.downstreamAuth(w, r); ok {
			writeAPIError(w, &APIError{Status: 501, Type: "invalid_request_error", Code: "responses_websocket_not_supported", Message: "use the native Responses HTTP API; WebSocket transport is not implemented"})
		}
	})
	for _, pattern := range []string{
		"GET /v1/responses/{response_id}", "DELETE /v1/responses/{response_id}",
		"POST /v1/responses/{response_id}/cancel", "GET /v1/responses/{response_id}/input_items",
		"POST /v1/responses/compact", "POST /v1/responses/input_tokens",
		"POST /v1/conversations", "GET /v1/conversations/{conversation_id}",
		"POST /v1/conversations/{conversation_id}", "DELETE /v1/conversations/{conversation_id}",
		"GET /v1/conversations/{conversation_id}/items", "POST /v1/conversations/{conversation_id}/items",
		"GET /v1/conversations/{conversation_id}/items/{item_id}", "DELETE /v1/conversations/{conversation_id}/items/{item_id}",
	} {
		s.apiMux.HandleFunc(pattern, s.nativeResponses)
	}
}

// Route the native protocol independently. Unknown Items, tools, fields and
// encrypted reasoning stay native; the Chat adapters never see this payload.
func (s *Server) nativeResponses(w http.ResponseWriter, r *http.Request) {
	closeIgnoredNativeBody(w, r)
	started := time.Now()
	requestID := newRequestID()
	w.Header().Set("X-Request-ID", requestID)
	tracked := &responseStateWriter{ResponseWriter: w}
	key, ok := s.downstreamAuth(tracked, r)
	if !ok {
		return
	}
	if r.Header.Get("Upgrade") != "" {
		writeAPIError(tracked, &APIError{Status: 501, Type: "invalid_request_error", Code: "responses_websocket_not_supported", Message: "WebSocket transport is not implemented"})
		return
	}
	resource := strings.TrimPrefix(r.URL.Path, "/v1/")
	for _, name := range []string{"response_id", "conversation_id", "item_id"} {
		if id := r.PathValue(name); id != "" && !validNativeObjectID(id) {
			writeAPIError(tracked, nativeObjectNotFound())
			return
		}
	}
	if len(r.URL.RawQuery) > 16<<10 {
		writeAPIError(tracked, &APIError{Status: 400, Type: "invalid_request_error", Code: "invalid_query", Message: "query is too large"})
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeAPIError(tracked, &APIError{Status: 400, Type: "invalid_request_error", Code: "invalid_query", Message: "query is invalid"})
		return
	}
	body, ticket, execution := s.admitNativeRequest(tracked, r, resource)
	if ticket == nil {
		return
	}
	defer ticket.Release()
	r = r.WithContext(ticket.Bind(r.Context()))
	var model string
	if value, present := body["model"]; present && json.Unmarshal(value, &model) != nil {
		writeAPIError(tracked, &APIError{Status: 400, Type: "invalid_request_error", Code: "invalid_model", Message: "model must be a string"})
		return
	}
	model = strings.TrimSpace(model)
	if len(model) > 300 {
		writeAPIError(tracked, &APIError{Status: 400, Type: "invalid_request_error", Code: "invalid_model", Message: "invalid model"})
		return
	}
	var stream bool
	if value, present := body["stream"]; present && json.Unmarshal(value, &stream) != nil {
		writeAPIError(tracked, &APIError{Status: 400, Type: "invalid_request_error", Code: "invalid_stream", Message: "stream must be a boolean"})
		return
	}
	if r.Method == http.MethodGet && query.Get("stream") == "true" {
		stream = true
	}
	type reference struct{ kind, id string }
	var refs []reference
	addOwner := func(kind, id string) error {
		if !validNativeObjectID(id) {
			return nativeObjectNotFound()
		}
		refs = append(refs, reference{kind, id})
		return nil
	}
	for name, kind := range map[string]string{"response_id": "response", "conversation_id": "conversation"} {
		if id := r.PathValue(name); id != "" {
			if err = addOwner(kind, id); err != nil {
				writeAPIError(tracked, err)
				return
			}
		}
	}
	if value := body["previous_response_id"]; hasSemanticValue(value) {
		var id string
		if json.Unmarshal(value, &id) != nil {
			writeAPIError(tracked, nativeObjectNotFound())
			return
		}
		if err = addOwner("response", id); err != nil {
			writeAPIError(tracked, err)
			return
		}
	}
	if value := body["conversation"]; hasSemanticValue(value) {
		var id string
		if json.Unmarshal(value, &id) != nil {
			var object struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(value, &object) != nil {
				writeAPIError(tracked, nativeObjectNotFound())
				return
			}
			id = object.ID
		}
		if err = addOwner("conversation", id); err != nil {
			writeAPIError(tracked, err)
			return
		}
	}
	// Stored item references are also account-bound and must not cross keys.
	for _, field := range []string{"input", "items"} {
		var inputItems []json.RawMessage
		if json.Unmarshal(body[field], &inputItems) != nil {
			continue
		}
		for _, rawItem := range inputItems {
			// Leave non-object entries to the upstream's schema validation.
			if rawItem[0] != '{' {
				continue
			}
			var item struct {
				Type string
				ID   json.RawMessage
			}
			if json.Unmarshal(rawItem, &item) != nil {
				writeAPIError(tracked, nativeObjectNotFound())
				return
			}
			if item.Type != "" && item.Type != "item_reference" {
				continue
			}
			var id string
			if len(item.ID) != 0 && json.Unmarshal(item.ID, &id) != nil {
				writeAPIError(tracked, nativeObjectNotFound())
				return
			}
			// ItemReference.type defaults to item_reference when omitted/null.
			if item.Type == "item_reference" || id != "" {
				if err = addOwner("item", id); err != nil {
					writeAPIError(tracked, err)
					return
				}
			}
		}
	}
	// Reference extraction can decode a large input array. Acquire the
	// execution plan before any ownership lookup or database reservation.
	if execution != nil {
		if err := ticket.Update(r.Context(), admission.Execute, *execution); err != nil {
			writeMemoryError(tracked, err)
			return
		}
	}
	var pinned *Route
	var pinnedModel string
	for _, ref := range refs {
		owner, candidate, ownerErr := s.resolveNativeOwner(r.Context(), key, ref.kind, ref.id)
		if ownerErr != nil {
			writeAPIError(tracked, ownerErr)
			return
		}
		if pinned == nil {
			pinnedModel = owner.Model
		} else if nativeAccountFingerprint(*pinned) != owner.Account {
			writeAPIError(tracked, nativeObjectNotFound())
			return
		}
		pinned = &candidate
	}
	var groupID *int64
	var route Route
	if model != "" {
		if !KeyAllowsModel(key, model) {
			writeAPIError(tracked, &APIError{Status: 403, Type: "permission_error", Code: "model_not_allowed", Message: "API key is not allowed to use this model"})
			return
		}
		var routes []Route
		groupID, routes, err = s.store.ResolveModel(r.Context(), model)
		if err != nil {
			writeAPIError(tracked, &APIError{Status: 404, Type: "invalid_request_error", Code: "model_not_found", Message: "model not found"})
			return
		}
		for _, candidate := range routes {
			if nativeRouteEligible(candidate) && (pinned == nil || nativeAccountFingerprint(candidate) == nativeAccountFingerprint(*pinned)) {
				route = candidate
				break
			}
		}
	} else if pinned != nil {
		route = *pinned
		model = pinnedModel
	} else if resource == "conversations" {
		model, route, err = s.nativeConversationRoute(r.Context(), key, r.Header.Get("X-Gateway-Model"))
		if err != nil {
			writeAPIError(tracked, err)
			return
		}
	} else {
		writeAPIError(tracked, &APIError{Status: 400, Type: "invalid_request_error", Code: "invalid_model", Message: "model is required"})
		return
	}
	if route.ID == 0 {
		writeAPIError(tracked, &APIError{Status: 400, Type: "invalid_request_error", Code: "native_route_unavailable", Message: "no eligible native OpenAI route is available for this request or continuation"})
		return
	}
	if body != nil && hasSemanticValue(body["model"]) {
		putJSON(body, "model", route.UpstreamModel)
	}
	if body != nil && resource == "responses" {
		if err = s.applyNativeReasoningPolicy(key, model, route, body); err != nil {
			writeAPIError(tracked, err)
			return
		}
	}
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	if err = s.store.ReserveRequest(r.Context(), key, model, requestID, started); err != nil {
		writeAPIError(tracked, err)
		return
	}
	defer s.store.EndRequest(requestID)
	record := RequestRecord{ID: requestID, KeyID: key.ID, KeyName: key.Name, ClientModel: model, GroupID: groupID, ActualRoute: &route, StartedAt: started, Usage: Usage{Quality: "unknown"}, TPSQuality: "unknown"}
	_, endpoint, _ := strings.Cut(r.Pattern, " ")
	record.Telemetry = &requestTelemetry{endpoint: endpoint, deliveryMode: "nonstream"}
	// Native opaque content is intentionally excluded from content logging;
	// ownership, usage, timing and errors still follow the normal log lifecycle.
	defer func() {
		record.DurationMS = time.Since(started).Milliseconds()
		record.HTTPStatus = tracked.status
		s.finishRequest(r.Context(), record)
	}()
	headers := http.Header{}
	for _, name := range []string{"OpenAI-Beta", "Last-Event-ID"} {
		if value := r.Header.Get(name); value != "" {
			headers.Set(name, value)
		}
	}
	if value := r.Header.Get("Idempotency-Key"); value != "" {
		sum := sha256.Sum256([]byte(stringKeyID(key.ID) + ":" + value))
		headers.Set("Idempotency-Key", hex.EncodeToString(sum[:]))
	}
	remember := func(ctx context.Context, object json.RawMessage) error {
		return s.rememberNativeObjects(ctx, key.ID, model, route, resource, object)
	}
	result := s.gateway.executeNativeResponses(r.Context(), tracked, route, r.Method, resource, query.Encode(), raw, stream, headers, remember)
	if result.Err != nil && result.Committed && stream && r.Context().Err() == nil {
		if writeErr := writeCommittedTimeout(tracked, result.Err, &result.Attempt); writeErr != nil {
			result.Err = failAttempt(&result.Attempt, r.Context(), nil, writeErr, "downstream_write")
		}
	}
	record.Attempts = []AttemptLog{result.Attempt}
	finalizeDiagnostics(record.Attempts, result.Err)
	if r.Method == http.MethodPost && (resource == "responses" || resource == "responses/compact") {
		record.Usage = result.Usage
		record.CostNano = ComputeCost(route, result.Usage)
	}
	record.Success = result.Err == nil
	record.FinalError = safeClientError(result.Err)
	if stream {
		record.Telemetry.deliveryMode = "native_responses"
		record.Telemetry.finishStream(started, result.Timing, result.Committed, result.Err)
	}
	if result.Err != nil && !result.Committed {
		publicErr := result.Err
		if api := timeoutAPIError(publicErr); api != nil {
			publicErr = api
		}
		var publicAPI *APIError
		if !errors.As(publicErr, &publicAPI) && result.HTTPStatus >= 400 && result.HTTPStatus <= 599 {
			publicErr = &APIError{Status: result.HTTPStatus, Type: "upstream_error", Code: "upstream_http_error", Message: safeHTTPStatus(result.HTTPStatus)}
		} else if !errors.As(publicErr, &publicAPI) {
			status := http.StatusBadGateway
			code, message := "native_upstream_error", "native upstream request failed"
			var diagnostic *diagnosticError
			if errors.As(publicErr, &diagnostic) {
				if strings.Contains(diagnostic.code, "timeout") {
					status = http.StatusGatewayTimeout
				}
				if diagnostic.code == "native_object_registration_failed" {
					status = http.StatusInternalServerError
					code = "native_object_registration_failed"
					message = "unable to record response ownership"
				}
			}
			publicErr = &APIError{Status: status, Type: "upstream_error", Code: code, Message: message}
		}
		writeAPIError(tracked, publicErr)
	}
	if result.Err == nil && r.Method == http.MethodDelete {
		kind, id := "response", r.PathValue("response_id")
		if r.PathValue("conversation_id") != "" {
			kind, id = "conversation", r.PathValue("conversation_id")
		}
		if r.PathValue("item_id") != "" {
			kind, id = "item", r.PathValue("item_id")
		}
		_ = s.store.deleteNativeResponseOwner(context.WithoutCancel(r.Context()), key.ID, kind, id)
	}
}

func stringKeyID(id int64) string { b, _ := json.Marshal(id); return string(b) }

func (s *Server) applyNativeReasoningPolicy(key DownstreamKey, model string, route Route, body map[string]json.RawMessage) error {
	var reasoning map[string]json.RawMessage
	if hasSemanticValue(body["reasoning"]) && (json.Unmarshal(body["reasoning"], &reasoning) != nil || reasoning == nil) {
		return &APIError{Status: 400, Type: "invalid_request_error", Code: "invalid_reasoning", Message: "reasoning must be an object"}
	}
	var effort string
	if value := reasoning["effort"]; hasSemanticValue(value) && json.Unmarshal(value, &effort) != nil {
		return &APIError{Status: 400, Type: "invalid_request_error", Code: "invalid_reasoning", Message: "reasoning.effort must be a string"}
	}
	request, _ := applyKeyReasoningPolicy(ChatRequest{Model: model, ReasoningEffort: effort, Raw: map[string]json.RawMessage{}}, key.ReasoningPolicy)
	if request.ReasoningEffort == effort && route.ReasoningEffortMap[effort] == "" {
		return nil
	}
	effort = request.ReasoningEffort
	if mapped, ok := route.ReasoningEffortMap[effort]; ok {
		effort = mapped
	}
	if reasoning == nil {
		reasoning = map[string]json.RawMessage{}
	}
	if effort == "" || effort == "default" {
		delete(reasoning, "effort")
	} else {
		putJSON(reasoning, "effort", effort)
	}
	putJSON(body, "reasoning", reasoning)
	return nil
}

func (s *Server) nativeConversationRoute(ctx context.Context, key DownstreamKey, requested string) (string, Route, error) {
	if requested != "" {
		if !KeyAllowsModel(key, requested) {
			return "", Route{}, nativeObjectNotFound()
		}
		_, routes, err := s.store.ResolveModel(ctx, requested)
		if err == nil {
			for _, route := range routes {
				if nativeRouteEligible(route) {
					return requested, route, nil
				}
			}
		}
		return "", Route{}, nativeObjectNotFound()
	}
	catalog, err := s.store.PublicModelCatalog(ctx, key)
	if err != nil {
		return "", Route{}, err
	}
	var selected Route
	var alias string
	for _, model := range catalog {
		_, routes, resolveErr := s.store.ResolveModel(ctx, model.ID)
		if resolveErr != nil {
			continue
		}
		for _, route := range routes {
			if nativeRouteEligible(route) {
				if selected.ID != 0 && nativeAccountFingerprint(selected) != nativeAccountFingerprint(route) {
					return "", Route{}, &APIError{Status: 400, Type: "invalid_request_error", Code: "native_account_ambiguous", Message: "multiple upstream accounts are eligible; choose one using the X-Gateway-Model header"}
				}
				if selected.ID == 0 {
					selected, alias = route, model.ID
				}
			}
		}
	}
	if selected.ID == 0 {
		return "", Route{}, nativeObjectNotFound()
	}
	return alias, selected, nil
}

func (s *Server) rememberNativeObjects(ctx context.Context, keyID int64, model string, route Route, resource string, raw json.RawMessage) error {
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil || object == nil {
		return nil
	}
	if nested := object["response"]; hasSemanticValue(nested) {
		if err := s.rememberNativeObjects(ctx, keyID, model, route, "responses", nested); err != nil {
			return err
		}
	}
	readID := func(value json.RawMessage) string { var id string; _ = json.Unmarshal(value, &id); return id }
	typeName := readID(object["object"])
	id := readID(object["id"])
	kind := ""
	if typeName == "response" || typeName == "response.deleted" {
		kind = "response"
	} else if typeName == "conversation" || typeName == "conversation.deleted" {
		kind = "conversation"
	} else if typeName == "" && strings.HasPrefix(resource, "responses") && readID(object["status"]) != "" {
		kind = "response"
	} else if typeName == "" && (resource == "conversations" || (strings.HasPrefix(resource, "conversations/") && !strings.Contains(resource, "/items"))) {
		kind = "conversation"
	}
	if kind != "" && id != "" {
		if err := s.store.rememberNativeResponse(ctx, keyID, kind, id, model, route); err != nil {
			return err
		}
	}
	for _, field := range []string{"output", "data"} {
		var items []map[string]json.RawMessage
		if json.Unmarshal(object[field], &items) == nil {
			for _, item := range items {
				if itemID := readID(item["id"]); itemID != "" {
					if err := s.store.rememberNativeResponse(ctx, keyID, "item", itemID, model, route); err != nil {
						return err
					}
				}
			}
		}
	}
	if value := object["item"]; hasSemanticValue(value) {
		var item struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(value, &item) == nil && item.ID != "" {
			if err := s.store.rememberNativeResponse(ctx, keyID, "item", item.ID, model, route); err != nil {
				return err
			}
		}
	}
	if value := object["conversation"]; hasSemanticValue(value) {
		var conversation struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(value, &conversation) == nil && conversation.ID != "" {
			if err := s.store.rememberNativeResponse(ctx, keyID, "conversation", conversation.ID, model, route); err != nil {
				return err
			}
		}
	}
	return nil
}

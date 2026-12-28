package app

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/FeatherGate/FeatherGate/internal/admission"
)

// The playground runs the same executors as the public API. It differs only in
// how the call is authorized: an administrator picks the target directly, and
// may borrow one downstream key's model allow-list and reasoning policy.
type playgroundInput struct {
	API        string          `json:"api"`
	TargetType string          `json:"target_type"`
	TargetID   int64           `json:"target_id"`
	BaseURL    string          `json:"base_url"`
	APIKey     string          `json:"api_key"`
	Protocol   string          `json:"protocol"`
	KeyID      *int64          `json:"key_id"`
	Request    json.RawMessage `json:"request"`
}

type playgroundRun struct {
	in        playgroundInput
	key       *DownstreamKey
	ticket    *admission.Ticket
	execution admission.Plan
	started   time.Time
}

func (in *playgroundInput) metadataBytes() int64 {
	return int64(len(in.API) + len(in.TargetType) + len(in.BaseURL) + len(in.APIKey) + len(in.Protocol))
}

func (s *Server) adminPlayground(w http.ResponseWriter, r *http.Request) {
	run := playgroundRun{started: time.Now()}
	if r.ContentLength > playgroundEnvelopeLimit {
		closeUnreadUpload(w, r)
		playgroundBodyTooLarge(w)
		return
	}
	ticket, err := s.memory.Begin(r.Context(), admission.Upload, admission.Plan{Growth: playgroundDecoderSlack})
	if err != nil {
		closeUnreadUpload(w, r)
		writeMemoryError(w, err)
		return
	}
	defer ticket.Release()
	run.ticket = ticket
	if !decodePlaygroundEnvelope(w, r, &run.in, ticket) {
		return
	}
	r = r.WithContext(ticket.Bind(r.Context()))
	// Only the envelope fields and copied RawMessage survive the decoder.
	in := &run.in
	extra := in.metadataBytes()
	if err := ticket.Update(r.Context(), admission.Upload, admission.Plan{Held: int64(cap(in.Request)) + extra}); err != nil {
		writeMemoryError(w, err)
		return
	}
	if run.in.KeyID != nil {
		key, err := s.store.Key(r.Context(), *run.in.KeyID)
		if err != nil {
			writeJSON(w, 404, map[string]any{"error": "downstream key not found"})
			return
		}
		run.key = &key
	}
	var kind admission.Kind
	var handle func(http.ResponseWriter, *http.Request, playgroundRun)
	switch run.in.API {
	case "", "chat":
		kind, handle = admission.Chat, s.playgroundChat
	case "responses":
		kind, handle = admission.Native, s.playgroundResponses
	case "transcriptions":
		kind, handle = admission.AudioJSON, s.playgroundTranscriptions
	case "decisions":
		kind, handle = admission.Decisions, s.playgroundDecisions
	default:
		writeJSON(w, 400, map[string]any{"error": "invalid api"})
		return
	}
	// An omitted request is rejected by each API's existing validator.
	if len(in.Request) != 0 {
		run.execution, err = admitJSON(r.Context(), ticket, in.Request, kind, extra)
		if err != nil {
			writeMemoryError(w, err)
			return
		}
	}
	handle(w, r, run)
}

// policy is nil without a borrowed key, exactly as for an unauthenticated
// strict validation; applyKeyReasoningPolicy then follows the client.
func (run playgroundRun) policy() *KeyReasoningPolicy {
	if run.key != nil {
		return &run.key.ReasoningPolicy
	}
	return nil
}

// allows applies the borrowed key's model allow-list to the public model ID.
func (run playgroundRun) allows(w http.ResponseWriter, model string) bool {
	if run.key == nil || KeyAllowsModel(*run.key, model) {
		return true
	}
	writeAPIError(w, &APIError{Status: 403, Type: "permission_error", Code: "model_not_allowed", Message: "API key is not allowed to use this model"})
	return false
}

// playgroundRoutes resolves the selected target. A false result means the
// response has already been written.
func (s *Server) playgroundRoutes(w http.ResponseWriter, r *http.Request, in playgroundInput, model string, imageOutput bool) ([]Route, *int64, bool) {
	switch in.TargetType {
	case "temporary":
		route := Route{ProviderName: "temporary", ProviderProtocol: in.Protocol, ProviderBaseURL: in.BaseURL, ProviderAPIKey: in.APIKey, ProviderStatus: "ready", UpstreamModel: model, Alias: model, Enabled: true, Available: true,
			Capabilities: Capabilities{Chat: CapabilityUnknown, Streaming: CapabilityUnknown, Tools: CapabilityUnknown, Reasoning: CapabilityUnknown, InputText: CapabilitySupported, InputImage: CapabilitySupported, InputAudio: CapabilitySupported, OutputText: CapabilitySupported}}
		if in.Protocol == ProtocolOpenAI && imageOutput {
			route.Capabilities.OutputImage = CapabilitySupported
		}
		return []Route{route}, nil, true
	case "route":
		route, err := s.store.Route(r.Context(), in.TargetID)
		if err != nil {
			notFound(w)
			return nil, nil, false
		}
		return []Route{route}, nil, true
	case "group":
		routes, err := s.store.GroupRoutes(r.Context(), in.TargetID)
		if err != nil {
			notFound(w)
			return nil, nil, false
		}
		id := in.TargetID
		return routes, &id, true
	}
	writeJSON(w, 400, map[string]any{"error": "invalid target_type"})
	return nil, nil, false
}

// playgroundAccounting adds what the public API never returns: the price of
// the call, the upstream's own usage object and the request that was sent.
func playgroundAccounting(result map[string]any, run playgroundRun, route *Route, usage Usage, attempts []AttemptLog) *int64 {
	result["upstream_requests"] = upstreamRequestDebugs(attempts)
	result["cost_nano"] = nil
	if len(usage.Raw) > 0 {
		result["usage_raw"] = usage.Raw
	}
	if run.key != nil {
		result["run_as_key"] = run.key.Name
	}
	if route == nil {
		return nil
	}
	cost := ComputeCost(*route, usage)
	if cost != nil {
		result["cost_nano"] = *cost
	}
	if breakdown := computeCostBreakdown(*route, usage); breakdown != nil {
		result["cost_breakdown"] = breakdown
	}
	return cost
}

func (s *Server) playgroundChat(w http.ResponseWriter, r *http.Request, run playgroundRun) {
	policy := KeyReasoningPolicy{}
	if borrowed := run.policy(); borrowed != nil {
		policy = *borrowed
	}
	req, err := decodeChatRequestWithPolicy(run.in.Request, run.policy())
	if err != nil {
		writeAPIError(w, err)
		return
	}
	removeRawMessages(req.Raw)
	run.in.Request = nil // don't carry a second raw copy through execution
	in, started := run.in, run.started
	if !run.allows(w, req.Model) {
		return
	}
	routes, groupID, ok := s.playgroundRoutes(w, r, in, req.Model, req.RequiresImageOutput)
	if !ok {
		return
	}
	if err := admitChatExecution(r.Context(), run.ticket, req, run.execution, false, true, routes); err != nil {
		writeMemoryError(w, err)
		return
	}
	requestID := newRequestID()
	if err = s.store.reservePlaygroundRequest(r.Context(), req.Model, requestID, started, run.key); err != nil {
		writeAPIError(w, err)
		return
	}
	defer s.store.EndRequest(requestID)
	req, reasoningAudit := applyKeyReasoningPolicy(req, policy)
	record := RequestRecord{Reasoning: reasoningAudit, ID: requestID, KeyName: "Playground", ClientModel: req.Model, GroupID: groupID, StartedAt: started, TPSQuality: "unknown", Usage: Usage{Quality: "unknown"}}
	response := s.startPlaygroundResponse(w, r)
	defer response.Close()
	ctx := withPlaygroundRun(response.ctx)
	if req.Stream {
		rec := &playgroundStreamCapture{}
		tracked := &responseStateWriter{ResponseWriter: rec}
		preExecuteMS := time.Since(started).Milliseconds()
		route, usage, text, ttft, attempts, execErr := s.gateway.ExecuteStream(ctx, tracked, req, routes)
		if ttft != nil {
			requestTTFT := preExecuteMS + *ttft
			ttft = &requestTTFT
		}
		record.Attempts = attempts
		record.FallbackCount = max(0, len(attempts)-1)
		record.DurationMS = time.Since(started).Milliseconds()
		record.ActualRoute = route
		record.Usage = usage
		record.ResponseText = text
		record.TTFTMS = ttft
		applyStreamingMetrics(&record, usage, attempts, execErr == nil)
		if execErr == nil {
			record.Success = true
		} else {
			record.FinalError = safeClientError(execErr)
			if tracked.status == 0 && ctx.Err() == nil {
				writeAPIError(tracked, execErr)
			}
		}
		record.HTTPStatus = tracked.status
		result := map[string]any{"api": "chat", "reasoning": reasoningAudit, "diagnostics": requestDiagnostics(attempts), "request_id": requestID, "success": record.Success, "http_status": record.HTTPStatus,
			"raw_sse": rec.rawSSE(), "text": text, "usage": usage, "ttft_ms": ttft, "tps": record.TPS, "tps_quality": record.TPSQuality, "attempts": attempts,
			"duration_ms": record.DurationMS, "credentials_persisted": false}
		record.CostNano = playgroundAccounting(result, run, route, usage, attempts)
		s.finishRequest(ctx, record)
		projectStoredStreamMetrics(result, attempts)
		if route != nil {
			result["actual_route"] = route.Alias
		}
		if execErr != nil {
			result["error"] = record.FinalError
		}
		response.writeResult(result)
		return
	}
	v, attempts, execErr := s.gateway.ExecuteNonStream(ctx, req, routes)
	record.Attempts = attempts
	record.FallbackCount = max(0, len(attempts)-1)
	record.DurationMS = time.Since(started).Milliseconds()
	result := map[string]any{"api": "chat", "request_id": requestID, "success": execErr == nil, "attempts": attempts, "duration_ms": record.DurationMS, "credentials_persisted": false, "reasoning": reasoningAudit}
	var route *Route
	if execErr != nil {
		if ctx.Err() == nil {
			record.HTTPStatus = apiStatus(execErr)
		}
		record.FinalError = safeClientError(execErr)
		result["error"] = record.FinalError
	} else {
		route = &v.route
		record.ActualRoute = route
		record.Success = true
		record.HTTPStatus = http.StatusOK
		record.Usage = v.usage
		record.ResponseText = v.text
		record.TPSQuality = "approximate"
		if v.usage.OutputTokens != nil && record.DurationMS > 0 {
			tps := float64(*v.usage.OutputTokens) / float64(record.DurationMS) * 1000
			record.TPS = &tps
		}
		result["response"] = redactImageResponse(v.payload)
		result["images"] = v.images
		result["text"] = v.text
		result["usage"] = v.usage
		result["actual_route"] = v.route.Alias
	}
	record.CostNano = playgroundAccounting(result, run, route, record.Usage, attempts)
	result["http_status"] = record.HTTPStatus
	result["diagnostics"] = requestDiagnostics(record.Attempts)
	s.finishRequest(ctx, record)
	response.writeResult(result)
}

// playgroundResponses sends one native Responses create call through the same
// single-dispatch transport as POST /v1/responses. Nothing is registered for
// later retrieval: the run is a test, not a client conversation.
func (s *Server) playgroundResponses(w http.ResponseWriter, r *http.Request, run playgroundRun) {
	invalid := func(code, message string) {
		writeAPIError(w, &APIError{Status: 400, Type: "invalid_request_error", Code: code, Message: message})
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(run.in.Request, &body) != nil || body == nil {
		invalid("invalid_json", "request must be a JSON object")
		return
	}
	run.in.Request = nil
	in, started := run.in, run.started
	var model string
	if json.Unmarshal(body["model"], &model) != nil || strings.TrimSpace(model) == "" || len(model) > 300 {
		invalid("invalid_model", "model is required")
		return
	}
	model = strings.TrimSpace(model)
	var stream bool
	if value, present := body["stream"]; present && json.Unmarshal(value, &stream) != nil {
		invalid("invalid_stream", "stream must be a boolean")
		return
	}
	if !run.allows(w, model) {
		return
	}
	routes, groupID, ok := s.playgroundRoutes(w, r, in, model, false)
	if !ok {
		return
	}
	var route *Route
	for i := range routes {
		if nativeRouteEligible(routes[i]) {
			route = &routes[i]
			break
		}
	}
	if route == nil {
		invalid("native_route_unavailable", "no eligible native OpenAI route is available for this target")
		return
	}
	putJSON(body, "model", route.UpstreamModel)
	policyKey := DownstreamKey{}
	if run.key != nil {
		policyKey = *run.key
	}
	var requested struct {
		Effort string `json:"effort"`
	}
	_ = json.Unmarshal(body["reasoning"], &requested)
	_, reasoningAudit := applyKeyReasoningPolicy(ChatRequest{Model: model, ReasoningEffort: requested.Effort, Raw: map[string]json.RawMessage{}}, policyKey.ReasoningPolicy)
	if err := s.applyNativeReasoningPolicy(policyKey, model, *route, body); err != nil {
		writeAPIError(w, err)
		return
	}
	// The Playground keeps an inner preview and emits a separate JSON result.
	run.execution.Growth += 2 * playgroundPreviewBytes
	if err := run.ticket.Update(r.Context(), admission.Execute, run.execution); err != nil {
		writeMemoryError(w, err)
		return
	}
	raw, _ := json.Marshal(body)
	requestID := newRequestID()
	if err := s.store.reservePlaygroundRequest(r.Context(), model, requestID, started, run.key); err != nil {
		writeAPIError(w, err)
		return
	}
	defer s.store.EndRequest(requestID)
	response := s.startPlaygroundResponse(w, r)
	defer response.Close()
	ctx := withPlaygroundRun(response.ctx)
	var output playgroundNativeCapture
	var inner http.ResponseWriter = &output
	var capture playgroundStreamCapture
	if stream {
		capture.ctx = ctx
		capture.responses = &playgroundResponseText{}
		inner = &capture
	}
	native := s.gateway.executeNativeResponses(ctx, inner, *route, http.MethodPost, "responses", "", raw, stream, http.Header{}, nil)
	if native.Err != nil && native.Committed && stream && ctx.Err() == nil {
		if writeErr := writeCommittedTimeout(inner, native.Err, &native.Attempt); writeErr != nil {
			native.Err = failAttempt(&native.Attempt, ctx, nil, writeErr, "downstream_write")
		}
	}
	attempts := []AttemptLog{native.Attempt}
	finalizeDiagnostics(attempts, native.Err)
	record := RequestRecord{ID: requestID, KeyName: "Playground", ClientModel: model, GroupID: groupID, ActualRoute: route, StartedAt: started, DurationMS: time.Since(started).Milliseconds(),
		Usage: native.Usage, TPSQuality: "unknown", Attempts: attempts, Success: native.Err == nil, FinalError: safeClientError(native.Err), Reasoning: reasoningAudit,
		TTFTMS: native.Attempt.TTFTMS, Telemetry: &requestTelemetry{endpoint: "/v1/responses", deliveryMode: "nonstream"}}
	if stream {
		record.Telemetry.deliveryMode = "native_responses"
		record.Telemetry.finishStream(started, native.Timing, native.Committed, native.Err)
	}
	switch {
	case native.Committed, native.HTTPStatus >= 400 && native.HTTPStatus <= 599:
		record.HTTPStatus = native.HTTPStatus
	case native.Err != nil && ctx.Err() == nil:
		record.HTTPStatus = http.StatusBadGateway
		if api := timeoutAPIError(native.Err); api != nil {
			record.HTTPStatus = api.Status
		}
	}
	result := map[string]any{"api": "responses", "request_id": requestID, "success": record.Success, "http_status": record.HTTPStatus, "attempts": attempts, "diagnostics": requestDiagnostics(attempts),
		"duration_ms": record.DurationMS, "ttft_ms": record.TTFTMS, "usage": native.Usage, "actual_route": route.Alias,
		"reasoning": reasoningAudit, "credentials_persisted": false}
	projectStoredStreamMetrics(result, attempts)
	if stream {
		result["raw_sse"] = capture.rawSSE()
		result["text"] = capture.responses.finish()
	} else {
		admission.Observe(ctx, int64(cap(output.body)), 2*int64(len(output.body)))
		result["text"] = responseOutputText(output.body)
		if len(output.body) <= playgroundPreviewBytes && json.Valid(output.body) {
			result["response"] = json.RawMessage(output.body)
		}
	}
	if native.Err != nil {
		result["error"] = record.FinalError
	}
	record.ResponseText, _ = result["text"].(string)
	record.CostNano = playgroundAccounting(result, run, route, native.Usage, attempts)
	s.finishRequest(ctx, record)
	response.writeResult(result)
}

func responseOutputText(raw []byte) string {
	var response struct {
		Output []struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
	}
	if json.Unmarshal(raw, &response) != nil {
		return ""
	}
	var text strings.Builder
	for _, item := range response.Output {
		for _, part := range item.Content {
			if part.Type == "output_text" {
				text.WriteString(part.Text)
			}
		}
	}
	return text.String()
}

var playgroundAudioContentTypes = map[string]string{
	".flac": "audio/flac",
	".m4a":  "audio/mp4",
	".mp3":  "audio/mpeg",
	".mp4":  "audio/mp4",
	".mpeg": "audio/mpeg",
	".mpga": "audio/mpeg",
	".oga":  "audio/ogg",
	".ogg":  "audio/ogg",
	".opus": "audio/opus",
	".wav":  "audio/wav",
	".webm": "audio/webm",
}

func playgroundAudioContentType(filename, declared string) (string, error) {
	declared = strings.TrimSpace(declared)
	if declared != "" {
		if strings.ContainsAny(declared, "\r\n") {
			return "", transcriptionError("invalid_file", "file.content_type is invalid")
		}
		if _, _, err := mime.ParseMediaType(declared); err != nil {
			return "", transcriptionError("invalid_file", "file.content_type must be a valid MIME type")
		}
		return declared, nil
	}
	if ext := strings.ToLower(path.Ext(filename)); ext != "" {
		if ct, ok := playgroundAudioContentTypes[ext]; ok {
			return ct, nil
		}
		if ct := mime.TypeByExtension(ext); ct != "" {
			return ct, nil
		}
	}
	return "application/octet-stream", nil
}

func playgroundMultipartScalar(raw json.RawMessage) (string, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return "", false
	}
	switch raw[0] {
	case '"':
		var value string
		if json.Unmarshal(raw, &value) != nil {
			return "", false
		}
		return value, true
	case 't', 'f':
		var value bool
		if json.Unmarshal(raw, &value) != nil {
			return "", false
		}
		return string(raw), true
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		var value json.Number
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if dec.Decode(&value) != nil {
			return "", false
		}
		return string(raw), true
	default:
		return "", false
	}
}

func buildPlaygroundTranscriptionMultipart(raw json.RawMessage) ([]byte, string, error) {
	var top map[string]json.RawMessage
	if json.Unmarshal(raw, &top) != nil || top == nil {
		return nil, "", transcriptionError("invalid_json", "request must be a JSON object")
	}
	var model string
	if rawModel, ok := top["model"]; ok && hasSemanticValue(rawModel) {
		if json.Unmarshal(rawModel, &model) != nil {
			return nil, "", transcriptionError("invalid_model", "model must be a string")
		}
	}
	if strings.TrimSpace(model) == "" {
		return nil, "", transcriptionError("missing_model", "model is required")
	}
	rawFile, ok := top["file"]
	if !ok || !hasSemanticValue(rawFile) {
		return nil, "", transcriptionError("missing_file", "file is required")
	}
	if trimmed := bytes.TrimSpace(rawFile); len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, "", transcriptionError("invalid_file", "file must be an object with base64 data")
	}
	var fileSpec struct {
		Data        string `json:"data"`
		Filename    string `json:"filename"`
		ContentType string `json:"content_type"`
	}
	fileDec := json.NewDecoder(bytes.NewReader(rawFile))
	fileDec.DisallowUnknownFields()
	if err := fileDec.Decode(&fileSpec); err != nil {
		return nil, "", transcriptionError("invalid_file", "file must be an object with data, optional filename, and optional content_type")
	}
	encoded := strings.TrimSpace(fileSpec.Data)
	if encoded == "" {
		return nil, "", transcriptionError("missing_file", "file.data is required")
	}
	if isDataURL(encoded) {
		return nil, "", transcriptionError("invalid_file", "file.data must be raw base64 without a data: URL prefix")
	}
	fileBytes, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, "", transcriptionError("invalid_file", "file.data must be valid base64")
	}
	filename := strings.TrimSpace(fileSpec.Filename)
	if filename == "" {
		filename = "audio"
	}
	contentType, err := playgroundAudioContentType(filename, fileSpec.ContentType)
	if err != nil {
		return nil, "", err
	}

	buf := playgroundMultipartBody{limit: min(32<<20, (1<<20)+2*len(raw))}
	writer := multipart.NewWriter(&buf)
	if err := writer.WriteField("model", model); err != nil {
		return nil, "", playgroundMultipartError(err, "failed to encode model field")
	}
	keys := make([]string, 0, len(top))
	for key := range top {
		if key != "model" && key != "file" {
			if key == "" || strings.ContainsAny(key, "\r\n") {
				return nil, "", transcriptionError("invalid_field", "invalid multipart field name")
			}
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		valRaw := bytes.TrimSpace(top[key])
		if len(valRaw) == 0 || bytes.Equal(valRaw, []byte("null")) {
			continue
		}
		if valRaw[0] == '{' {
			return nil, "", transcriptionError("invalid_field", fmt.Sprintf("field %q cannot be a JSON object", key))
		}
		if valRaw[0] == '[' {
			// The full document is valid JSON. Visit one array item at a
			// time so a rejected multipart cannot expand the whole array.
			items := json.NewDecoder(bytes.NewReader(valRaw))
			if _, err := items.Token(); err != nil {
				return nil, "", transcriptionError("invalid_field", fmt.Sprintf("field %q must be a valid array", key))
			}
			var item json.RawMessage
			for items.More() {
				if err := items.Decode(&item); err != nil {
					return nil, "", transcriptionError("invalid_field", fmt.Sprintf("field %q must be a valid array", key))
				}
				text, ok := playgroundMultipartScalar(item)
				if !ok {
					return nil, "", transcriptionError("invalid_field", fmt.Sprintf("array field %q elements must be strings, numbers, or booleans", key))
				}
				if err := writer.WriteField(key, text); err != nil {
					return nil, "", playgroundMultipartError(err, "failed to encode multipart field")
				}
			}
			continue
		}
		text, ok := playgroundMultipartScalar(valRaw)
		if !ok {
			return nil, "", transcriptionError("invalid_field", fmt.Sprintf("field %q must be a string, number, boolean, or array", key))
		}
		if err := writer.WriteField(key, text); err != nil {
			return nil, "", playgroundMultipartError(err, "failed to encode multipart field")
		}
	}
	quoteEscaper := strings.NewReplacer("\\", "\\\\", `"`, `\"`, "\r", "", "\n", "")
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, quoteEscaper.Replace(filename)))
	header.Set("Content-Type", contentType)
	part, err := writer.CreatePart(header)
	if err != nil {
		return nil, "", playgroundMultipartError(err, "failed to encode file part")
	}
	if _, err := part.Write(fileBytes); err != nil {
		return nil, "", playgroundMultipartError(err, "failed to write file part")
	}
	if err := writer.Close(); err != nil {
		return nil, "", playgroundMultipartError(err, "failed to finalize multipart body")
	}
	return buf.data, writer.Boundary(), nil
}

func (s *Server) playgroundTranscriptions(w http.ResponseWriter, r *http.Request, run playgroundRun) {
	raw, boundary, err := buildPlaygroundTranscriptionMultipart(run.in.Request)
	run.in.Request = nil
	if err != nil {
		writeAPIError(w, err)
		return
	}
	req, err := parseTranscription(raw, boundary)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	// Base64 and the outer JSON have been dropped. Retain the actual MIME
	// buffer and allow room for its model rewrite on every replay.
	run.execution = admission.Multipart(raw).Execute
	run.execution.Held += run.in.metadataBytes()
	s.playgroundNonStreamPassthrough(w, r, run, "transcriptions", transcriptionEndpoint, req, func(result map[string]any, v attemptResult) string {
		var text string
		ct := ""
		if len(v.contentType) > 0 {
			ct = v.contentType[0]
		}
		media, _, _ := mime.ParseMediaType(ct)
		isJSON := media == "application/json" || strings.HasSuffix(media, "+json") || (media == "" && json.Valid(v.payload))
		if isJSON && json.Valid(v.payload) {
			if len(v.payload) <= 2<<20 {
				result["response"] = json.RawMessage(v.payload)
			}
			var parsed struct {
				Text string `json:"text"`
			}
			if json.Unmarshal(v.payload, &parsed) == nil {
				text = parsed.Text
			}
		} else {
			text = truncateUTF8(string(v.payload), 2<<20)
		}
		result["text"] = text
		return text
	})
}

func (s *Server) playgroundDecisions(w http.ResponseWriter, r *http.Request, run playgroundRun) {
	req, err := parseDecisionsRequest(run.in.Request)
	run.in.Request = nil
	if err != nil {
		writeAPIError(w, err)
		return
	}
	s.playgroundNonStreamPassthrough(w, r, run, "decisions", decisionsEndpoint, req, func(result map[string]any, v attemptResult) string {
		result["text"] = ""
		if len(v.payload) <= 2<<20 && json.Valid(v.payload) {
			result["response"] = json.RawMessage(v.payload)
			var parsed struct {
				Answers json.RawMessage `json:"answers"`
			}
			if json.Unmarshal(v.payload, &parsed) == nil && hasSemanticValue(parsed.Answers) {
				result["answers"] = parsed.Answers
			}
		}
		return ""
	})
}

func (s *Server) playgroundNonStreamPassthrough(w http.ResponseWriter, r *http.Request, run playgroundRun, apiName, endpoint string, req ChatRequest, formatResult func(map[string]any, attemptResult) string) {
	in, started := run.in, run.started
	if !run.allows(w, req.Model) {
		return
	}
	if in.TargetType == "temporary" && in.Protocol != ProtocolOpenAI {
		writeAPIError(w, &APIError{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: "unsupported_protocol", Message: "temporary target for " + apiName + " requires protocol openai"})
		return
	}
	routes, groupID, ok := s.playgroundRoutes(w, r, in, req.Model, false)
	if !ok {
		return
	}
	routes, err := transcriptionReplayRoutes(req, routes)
	if err != nil {
		writeMemoryError(w, err)
		return
	}
	if err := run.ticket.Update(r.Context(), admission.Execute, run.execution); err != nil {
		writeMemoryError(w, err)
		return
	}
	requestID := newRequestID()
	if err := s.store.reservePlaygroundRequest(r.Context(), req.Model, requestID, started, run.key); err != nil {
		writeAPIError(w, err)
		return
	}
	defer s.store.EndRequest(requestID)
	record := RequestRecord{
		ID: requestID, KeyName: "Playground", ClientModel: req.Model, GroupID: groupID, StartedAt: started,
		TPSQuality: "unknown", Usage: Usage{Quality: "unknown"},
		Telemetry: &requestTelemetry{endpoint: endpoint, deliveryMode: "nonstream"},
	}
	response := s.startPlaygroundResponse(w, r)
	defer response.Close()
	ctx := withPlaygroundRun(response.ctx)
	v, attempts, execErr := s.gateway.ExecuteNonStream(ctx, req, routes)
	record.Attempts = attempts
	record.FallbackCount = max(0, len(attempts)-1)
	record.DurationMS = time.Since(started).Milliseconds()
	result := map[string]any{
		"api": apiName, "request_id": requestID, "success": execErr == nil,
		"attempts": attempts, "duration_ms": record.DurationMS, "credentials_persisted": false,
	}
	var route *Route
	if execErr != nil {
		if ctx.Err() == nil {
			record.HTTPStatus = apiStatus(execErr)
		}
		record.FinalError = safeClientError(execErr)
		result["error"] = record.FinalError
	} else {
		route = &v.route
		record.ActualRoute = route
		record.Success = true
		record.HTTPStatus = v.attempt.HTTPStatus
		if record.HTTPStatus == 0 {
			record.HTTPStatus = http.StatusOK
		}
		record.Usage = v.usage
		record.TPSQuality = "approximate"
		if v.usage.OutputTokens != nil && record.DurationMS > 0 {
			tps := float64(*v.usage.OutputTokens) / float64(record.DurationMS) * 1000
			record.TPS = &tps
		}
		record.ResponseText = formatResult(result, v)
		result["usage"] = v.usage
		result["actual_route"] = v.route.Alias
	}
	record.CostNano = playgroundAccounting(result, run, route, record.Usage, attempts)
	result["http_status"] = record.HTTPStatus
	result["diagnostics"] = requestDiagnostics(record.Attempts)
	s.finishRequest(ctx, record)
	response.writeResult(result)
}

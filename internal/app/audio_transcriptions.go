package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"

	"github.com/FeatherGate/FeatherGate/internal/admission"
)

const (
	transcriptionEndpoint = "/v1/audio/transcriptions"
	// mime/multipart.Writer encodes 30 random bytes as hexadecimal.
	transcriptionBoundaryBytes = 60
	// Allow ordinary header and model rewrites without reducing the 32 MiB
	// upload limit. Bound expansion independently of the number of parts.
	transcriptionReplaySlack = 1 << 20
)

func (s *Server) audioTranscriptions(w http.ResponseWriter, r *http.Request) {
	s.publicCompletion(w, r, transcriptionEndpoint)
}

func transcriptionModel(route Route) bool {
	model := strings.ToLower(route.UpstreamModel)
	c := route.Capabilities
	return strings.Contains(model, "transcribe") || model == "whisper-1" ||
		(c.Chat == CapabilityUnsupported && c.InputAudio == CapabilitySupported && c.OutputText == CapabilitySupported)
}

func transcriptionError(code, message string) *APIError {
	return &APIError{Status: 400, Type: "invalid_request_error", Code: code, Message: message}
}

func transcriptionBoundary(w http.ResponseWriter, r *http.Request) (string, bool) {
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "multipart/form-data" {
		writeAPIError(w, &APIError{Status: 415, Type: "invalid_request_error", Code: "unsupported_media_type", Message: "Content-Type must be multipart/form-data"})
		return "", false
	}
	if params["boundary"] == "" {
		writeAPIError(w, transcriptionError("invalid_multipart", "multipart/form-data boundary is required"))
		return "", false
	}
	return params["boundary"], true
}

// Keep one bounded upload for replay. Never use ParseMultipartForm, which can
// spool files to disk and separates file parts from ordered, repeated fields.
type transcriptionForm struct {
	raw        []byte
	boundary   string
	fileBytes  int64
	replayBase int // all encoded bytes except the replacement model value
}

// Discovered model IDs need not obey the manual catalog's 300-byte limit.
// Check each selected route before reservation and again before allocation.
func (f *transcriptionForm) replaySize(upstreamModel string) (int, error) {
	if len(upstreamModel) > len(f.raw)+transcriptionReplaySlack-f.replayBase {
		return 0, memoryLimitError()
	}
	return f.replayBase + len(upstreamModel), nil
}

func (f *transcriptionForm) placeholder() []byte {
	data, _ := json.Marshal(map[string]string{"file": fmt.Sprintf("[audio %d bytes]", f.fileBytes)})
	return data
}

func parseTranscription(raw []byte, boundary string) (ChatRequest, error) {
	f := &transcriptionForm{raw: raw, boundary: boundary}
	reader := multipart.NewReader(bytes.NewReader(raw), boundary)
	var model string
	var hasFile, hasModel bool
	invalid := transcriptionError("invalid_multipart", "invalid multipart/form-data body")
	for {
		part, err := reader.NextRawPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return ChatRequest{}, invalid
		}
		// Mirror Writer.CreatePart, including empty parts and repeated
		// header values. The first boundary has no leading CRLF.
		if f.replayBase != 0 {
			f.replayBase += len("\r\n")
		}
		f.replayBase += len("--") + transcriptionBoundaryBytes + len("\r\n\r\n")
		for key, values := range part.Header {
			for _, value := range values {
				f.replayBase += len(key) + len(": ") + len(value) + len("\r\n")
			}
		}
		name := part.FormName()
		switch name {
		case "model", "stream":
			if part.FileName() != "" {
				return ChatRequest{}, invalid
			}
			value, err := io.ReadAll(part)
			if err != nil {
				return ChatRequest{}, invalid
			}
			field := strings.TrimSpace(string(value))
			if name == "model" {
				if hasModel {
					return ChatRequest{}, transcriptionError("invalid_model", "provide exactly one model")
				}
				model, hasModel = field, true
			} else {
				if !strings.EqualFold(field, "false") && field != "0" {
					return ChatRequest{}, transcriptionError("unsupported_stream", "stream is not supported for audio transcriptions")
				}
				f.replayBase += len(value)
			}
		default:
			n, err := io.Copy(io.Discard, part)
			if err != nil {
				return ChatRequest{}, invalid
			}
			f.replayBase += int(n)
			if name == "file" {
				hasFile = true
				f.fileBytes += n
			}
		}
		if f.replayBase > len(raw)+transcriptionReplaySlack {
			return ChatRequest{}, memoryLimitError()
		}
	}
	if model == "" {
		return ChatRequest{}, transcriptionError("missing_model", "model is required")
	}
	if !hasFile {
		return ChatRequest{}, transcriptionError("missing_file", "file is required")
	}
	f.replayBase += len("\r\n--") + transcriptionBoundaryBytes + len("--\r\n")
	// The client alias is replaced. Only the selected route determines
	// whether the remaining space can hold the actual upstream model.
	if f.replayBase > len(raw)+transcriptionReplaySlack {
		return ChatRequest{}, memoryLimitError()
	}
	return ChatRequest{Model: model, transcription: f}, nil
}

// An exact capacity prevents a small boundary or model change from doubling
// a large buffer. Fail closed if the multipart writer's framing changes.
type transcriptionReplay []byte

func (b *transcriptionReplay) Write(p []byte) (int, error) {
	if len(p) > cap(*b)-len(*b) {
		return 0, memoryLimitError()
	}
	*b = append(*b, p...)
	return len(p), nil
}

func (f *transcriptionForm) request(ctx context.Context, target string, route Route) (*http.Request, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	size, err := f.replaySize(route.UpstreamModel)
	if err != nil {
		return nil, err
	}
	reader := multipart.NewReader(bytes.NewReader(f.raw), f.boundary)
	body := make(transcriptionReplay, 0, size)
	writer := multipart.NewWriter(&body)
	scratch := make([]byte, min(size, 32<<10))
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// NextRawPart preserves transfer encodings and the original MIME headers.
		part, err := reader.NextRawPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		dst, err := writer.CreatePart(part.Header)
		if err != nil {
			return nil, err
		}
		if part.FormName() == "model" {
			_, err = io.WriteString(dst, route.UpstreamModel)
		} else {
			_, err = io.CopyBuffer(dst, part, scratch)
		}
		if err != nil {
			return nil, err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	admission.Encoded(ctx, cap(body))
	req.Header.Set("Content-Type", writer.FormDataContentType())
	setBearer(req, route.ProviderAPIKey)
	return req, nil
}

func (f *transcriptionForm) debugRequest(method, target string, route Route) *UpstreamRequestDebug {
	redact := func(value string) string {
		if route.ProviderAPIKey == "" {
			return value
		}
		return strings.ReplaceAll(value, route.ProviderAPIKey, "[REDACTED]")
	}
	debug := &UpstreamRequestDebug{Method: method, URL: redact(target)}
	reader := multipart.NewReader(bytes.NewReader(f.raw), f.boundary)
	fields := map[string]any{}
	for {
		part, err := reader.NextRawPart()
		if err != nil {
			break
		}
		name := part.FormName()
		if name == "file" {
			fileInfo := map[string]any{"bytes": f.fileBytes}
			if filename := part.FileName(); filename != "" {
				fileInfo["filename"] = shortenDebugString(redact(filename))
			}
			if ct := part.Header.Get("Content-Type"); ct != "" {
				fileInfo["content_type"] = shortenDebugString(redact(ct))
			}
			fields["file"] = fileInfo
			_, _ = io.Copy(io.Discard, part)
			continue
		}
		val := route.UpstreamModel
		if name != "model" {
			data, err := io.ReadAll(io.LimitReader(part, upstreamDebugStringLimit+1))
			if err != nil {
				continue
			}
			val = shortenDebugString(redact(string(data)))
		}
		if existing, ok := fields[name]; ok {
			if list, ok := existing.([]string); ok {
				fields[name] = append(list, val)
			} else if first, ok := existing.(string); ok {
				fields[name] = []string{first, val}
			}
		} else {
			fields[name] = val
		}
	}
	if len(fields) > 0 {
		debug.Body = fields
	}
	return debug
}

func transcriptionUsage(contentType string, body []byte, secret string) Usage {
	unknown := Usage{Quality: "unknown"}
	media, _, _ := mime.ParseMediaType(contentType)
	if media != "application/json" && !strings.HasSuffix(media, "+json") {
		return unknown
	}
	var result struct {
		Usage json.RawMessage `json:"usage"`
	}
	if json.Unmarshal(body, &result) != nil {
		return unknown
	}
	raw := boundedUsageRaw(result.Usage)
	var kind struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &kind) != nil || (secret != "" && bytes.Contains(raw, []byte(secret))) {
		return unknown
	}
	switch kind.Type {
	case "tokens":
		u := nativeResponsesUsage(map[string]json.RawMessage{"usage": raw})
		var details struct {
			InputTokenDetails struct {
				Audio json.RawMessage `json:"audio_tokens"`
			} `json:"input_token_details"`
		}
		if u.Quality == "real" && u.AudioInputTokens == nil && json.Unmarshal(raw, &details) == nil {
			u.AudioInputTokens = nonNegativeJSONInt64(details.InputTokenDetails.Audio)
		}
		return u
	case "duration":
		unknown.Raw = raw
		var dur struct {
			Seconds *float64 `json:"seconds"`
		}
		const maxDurationSeconds = float64(math.MaxInt64 / 2000)
		if json.Unmarshal(raw, &dur) == nil && dur.Seconds != nil && !math.IsNaN(*dur.Seconds) && !math.IsInf(*dur.Seconds, 0) && *dur.Seconds >= 0 && *dur.Seconds <= maxDurationSeconds {
			ms := int64(math.Round(*dur.Seconds * 1000))
			return Usage{AudioDurationMS: &ms, Quality: "real", Raw: raw}
		}
	}
	return unknown
}

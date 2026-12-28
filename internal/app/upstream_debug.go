package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"
)

const upstreamDebugStringLimit = 2000

// UpstreamRequestDebug is what the gateway sent upstream for one attempt. It is
// captured for playground runs only and never written to the request log:
// credentials are removed, long strings (base64 media, long prompts) are cut.
type UpstreamRequestDebug struct {
	Ordinal int    `json:"ordinal"`
	Method  string `json:"method"`
	URL     string `json:"url"`
	Body    any    `json:"body,omitempty"`
}

func captureUpstreamRequest(ctx context.Context, attempt *AttemptLog, req *http.Request, providerKey string) {
	if !isPlaygroundRun(ctx) || req == nil {
		return
	}
	var body []byte
	if req.GetBody != nil {
		if reader, err := req.GetBody(); err == nil {
			body, _ = io.ReadAll(io.LimitReader(reader, 32<<20))
			reader.Close()
		}
	}
	attempt.UpstreamRequest = newUpstreamRequestDebug(req.Method, req.URL.String(), body, providerKey)
}

func newUpstreamRequestDebug(method, target string, body []byte, providerKey string) *UpstreamRequestDebug {
	redact := func(value string) string {
		if providerKey == "" {
			return value
		}
		return strings.ReplaceAll(value, providerKey, "[REDACTED]")
	}
	debug := &UpstreamRequestDebug{Method: method, URL: redact(target)}
	if len(bytes.TrimSpace(body)) == 0 {
		return debug
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var document any
	if decoder.Decode(&document) != nil {
		debug.Body = shortenDebugString(redact(string(body)))
		return debug
	}
	debug.Body = shortenDebugValue(document, redact)
	return debug
}

func shortenDebugValue(value any, redact func(string) string) any {
	switch typed := value.(type) {
	case string:
		return shortenDebugString(redact(typed))
	case []any:
		for i := range typed {
			typed[i] = shortenDebugValue(typed[i], redact)
		}
	case map[string]any:
		for key := range typed {
			typed[key] = shortenDebugValue(typed[key], redact)
		}
	}
	return value
}

func shortenDebugString(value string) string {
	if len(value) <= upstreamDebugStringLimit {
		return value
	}
	return truncateUTF8(value, 200) + fmt.Sprintf("…[%d chars]", utf8.RuneCountInString(value))
}

// upstreamRequestDebugs lists the captured requests in attempt order.
func upstreamRequestDebugs(attempts []AttemptLog) []UpstreamRequestDebug {
	out := []UpstreamRequestDebug{}
	for _, attempt := range attempts {
		if attempt.UpstreamRequest != nil {
			debug := *attempt.UpstreamRequest
			debug.Ordinal = attempt.Ordinal
			out = append(out, debug)
		}
	}
	return out
}

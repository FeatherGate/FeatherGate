package app

import (
	"bytes"
	"context"
	"encoding/json"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/FeatherGate/FeatherGate/internal/admission"
)

// Playground keeps the provider response buffered for its existing diagnostic
// result. This optional outer transport only keeps the browser connection alive.
type playgroundResponse struct {
	ctx    context.Context
	w      http.ResponseWriter
	stream *sseKeepAliveWriter
	cancel context.CancelFunc
}

func acceptsPlaygroundSSE(header string) bool {
	for _, value := range strings.Split(header, ",") {
		mediaType, params, err := mime.ParseMediaType(strings.TrimSpace(value))
		if err != nil || mediaType != "text/event-stream" {
			continue
		}
		if quality, ok := params["q"]; ok {
			q, err := strconv.ParseFloat(quality, 64)
			if err != nil || !(q > 0 && q <= 1) {
				continue
			}
		}
		return true
	}
	return false
}

// Call only after validation, route resolution and reservation, so their HTTP
// errors (and the surrounding authentication middleware) retain JSON statuses.
func (s *Server) startPlaygroundResponse(w http.ResponseWriter, r *http.Request) *playgroundResponse {
	response := &playgroundResponse{ctx: r.Context(), w: w}
	if !acceptsPlaygroundSSE(r.Header.Get("Accept")) {
		return response
	}
	response.ctx, response.cancel = context.WithCancel(r.Context())
	response.stream = newSSEKeepAliveWriter(response.ctx, r.Context(), response.cancel, w, s.sseKeepAliveInterval)
	// Flush now, before an upstream request or its response headers can block.
	if _, err := response.stream.Write([]byte(": keep-alive\n\n")); err == nil {
		_ = response.stream.FlushError()
	}
	return response
}

func (p *playgroundResponse) Close() {
	if p.stream != nil {
		p.stream.Close()
		p.cancel()
	}
}

func (p *playgroundResponse) writeResult(result map[string]any) {
	// Join the heartbeat before encoding so comments cannot split the
	// terminal event or follow it on the wire.
	if p.stream != nil {
		p.stream.Close()
	}
	// Marshal uses a scratch buffer and returns a separate byte slice.
	// Count known large result fields first, then the actual output capacity.
	held, growth := playgroundResultMemory(result)
	admission.Observe(p.ctx, held, growth)
	payload, err := json.Marshal(result)
	if err != nil {
		if p.stream == nil {
			http.Error(p.w, "internal server error", http.StatusInternalServerError)
		}
		return
	}
	admission.Observe(p.ctx, held+int64(cap(payload)), 0)
	if p.stream == nil {
		p.w.Header().Set("Content-Type", "application/json; charset=utf-8")
		p.w.WriteHeader(http.StatusOK)
		if _, err := p.w.Write(payload); err == nil {
			_, _ = p.w.Write([]byte("\n"))
		}
		return
	}
	for _, part := range [][]byte{[]byte("event: result\ndata: "), payload, []byte("\n\n")} {
		if _, err := p.stream.Write(part); err != nil {
			return
		}
	}
	_ = p.stream.FlushError()
}

// Estimate the large values in the result without serializing it a second
// time. Debug fields may contain nested objects, and a '<' can expand from
// one byte to six. Small fixed diagnostic fields use the normal headroom.
func playgroundResultMemory(result map[string]any) (held, growth int64) {
	var wire int64
	text := func(s string) {
		held += int64(len(s))
		wire += int64(len(s))
		for _, r := range s {
			switch {
			case r == '<' || r == '>' || r == '&' || r < 32:
				wire += 5
			case r == '\u2028' || r == '\u2029':
				wire += 3
			case r == '"' || r == '\\':
				wire++
			}
		}
	}
	var account func(any)
	account = func(field any) {
		switch v := field.(type) {
		case string:
			text(v)
		case json.RawMessage:
			held += int64(cap(v))
			wire += int64(len(v) + 5*(bytes.Count(v, []byte("<"))+bytes.Count(v, []byte(">"))+bytes.Count(v, []byte("&"))))
		case []GeneratedImage:
			for _, im := range v {
				text(im.URL)
			}
		case []UpstreamRequestDebug:
			for _, req := range v {
				account(req.Body)
			}
		case map[string]any:
			for k, val := range v {
				text(k)
				account(val)
			}
		case []any:
			for _, val := range v {
				account(val)
			}
		case []string:
			for _, val := range v {
				text(val)
			}
		}
	}
	account(result)
	return held, 2 * wire
}

package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/FeatherGate/FeatherGate/internal/admission"
)

// Only a small, literally empty object can use the cancellation reserve.
// JSON whitespace is narrower than Unicode whitespace. A whitespace-only
// body remains invalid, and any field (even null) requires normal admission.
func emptyNativeCancel(raw []byte) bool {
	if len(raw) == 0 {
		return true
	}
	if len(raw) > 1024 {
		return false
	}
	const whitespace = " \r\n\t"
	b := bytes.Trim(raw, whitespace)
	return len(b) >= 2 && b[0] == '{' && b[len(b)-1] == '}' && len(bytes.Trim(b[1:len(b)-1], whitespace)) == 0
}

// Non-POST requests never forward a body. Avoid HTTP/1 draining a stalled
// upload even when authentication or validation rejects it before admission.
func closeIgnoredNativeBody(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && (r.ContentLength != 0 || len(r.TransferEncoding) != 0) {
		closeUnreadUpload(w, r)
	}
}

// A nil ticket means the client has already received an error. Only a
// decoded POST still needs to switch to its execution plan in the handler.
func (s *Server) admitNativeRequest(w http.ResponseWriter, r *http.Request, resource string) (map[string]json.RawMessage, *admission.Ticket, *admission.Plan) {
	if r.Method != http.MethodPost {
		ticket, err := s.memory.Begin(r.Context(), admission.Execute, admission.ResponsePlan())
		if err != nil {
			writeMemoryError(w, err)
			return nil, nil, nil
		}
		return nil, ticket, nil
	}
	if ct := r.Header.Get("Content-Type"); ct != "" && !strings.HasPrefix(strings.ToLower(ct), "application/json") {
		writeAPIError(w, &APIError{Status: 415, Type: "invalid_request_error", Code: "unsupported_media_type", Message: "Content-Type must be application/json"})
		return nil, nil, nil
	}

	id := r.PathValue("response_id")
	cancel := id != "" && resource == "responses/"+id+"/cancel" && r.URL.RawQuery == "" && !r.URL.ForceQuery
	var raw []byte
	var ticket *admission.Ticket
	var ok bool
	// A declared zero length alone cannot exclude a chunked or understated
	// upload. The bounded probe verifies the entire empty cancellation body.
	if cancel && r.ContentLength <= 1024 {
		var control bool
		raw, ticket, control, ok = s.readPotentialCancel(w, r, maxPublicChatRequestBytes, emptyNativeCancel)
		if ok && control {
			return map[string]json.RawMessage{}, ticket, nil
		}
	} else {
		raw, ticket, ok = s.readPublicUpload(w, r, maxPublicChatRequestBytes)
	}
	if !ok {
		return nil, nil, nil
	}
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	invalid := &APIError{Status: 400, Type: "invalid_request_error", Code: "invalid_json", Message: "request must be a JSON object"}
	execution, err := admitJSON(r.Context(), ticket, raw, admission.Native, 0)
	if err != nil {
		ticket.Release()
		var api *APIError
		if errors.As(err, &api) && api.Code == "invalid_json" {
			err = invalid
		}
		writeMemoryError(w, err)
		return nil, nil, nil
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(raw, &body) != nil || body == nil {
		ticket.Release()
		writeAPIError(w, invalid)
		return nil, nil, nil
	}
	return body, ticket, &execution
}

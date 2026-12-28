package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

const cpaAuthUnavailableMessage = "auth_unavailable: no auth available (providers=antigravity, model=claude-opus-5-5-high)"
const cpaAuthUnavailableBody = `{"error":{"message":"` + cpaAuthUnavailableMessage + `","type":"server_error","code":"internal_server_error"}}`

func TestProviderHTTPErrorDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name, protocol, body, code, message string
		status                              int
	}{
		{"CPA503", ProtocolOpenAI, cpaAuthUnavailableBody, "internal_server_error", cpaAuthUnavailableMessage, 503},
		{"CPA404", ProtocolOpenAI, `{"error":{"code":404,"message":"Requested entity was not found.","status":"NOT_FOUND"}}`, "404", "Requested entity was not found.", 404},
		{"OpenAI404", ProtocolOpenAI, `{"error":{"message":"The model claude-opus-5-5-high does not exist","type":"invalid_request_error","code":"model_not_found"}}`, "model_not_found", "The model claude-opus-5-5-high does not exist", 404},
		{"Anthropic404", ProtocolAnthropic, `{"type":"error","error":{"type":"not_found_error","message":"model: claude-opus-5-5-high"},"request_id":"ignored"}`, "not_found_error", "model: claude-opus-5-5-high", 404},
		{"Gemini403", ProtocolGemini, `{"error":{"code":403,"message":"API key has insufficient permission","status":"PERMISSION_DENIED","details":[{"prompt":"not diagnostic"}]}}`, "403", "API key has insufficient permission", 403},
	} {
		for _, stream := range []bool{false, true} {
			name := tc.name + map[bool]string{false: "/nonstream", true: "/stream"}[stream]
			t.Run(name, func(t *testing.T) {
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
				}))
				defer up.Close()
				g := testServer(t, testStore(t)).gateway
				req := auditRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}]}`)
				req.Stream = stream
				route := diagnosticRoute(up.URL)
				route.ProviderProtocol = tc.protocol
				var attempts []AttemptLog
				var err error
				if stream {
					_, _, _, _, attempts, err = g.ExecuteStream(context.Background(), httptest.NewRecorder(), req, []Route{route})
				} else {
					_, attempts, err = g.ExecuteNonStream(context.Background(), req, []Route{route})
				}
				var apiErr *APIError
				if !errors.As(err, &apiErr) || apiErr.Status != tc.status || apiErr.UpstreamStatus != tc.status || apiErr.UpstreamCode != tc.code || apiErr.Code != "all_routes_failed" || apiErr.Message != "all upstream routes failed" || len(attempts) != 1 {
					t.Fatalf("public error changed: err=%v attempts=%+v", err, attempts)
				}
				a := attempts[0]
				if a.SafeError != safeHTTPStatus(tc.status) || a.HTTPStatus != tc.status || a.Diagnostics == nil || a.Diagnostics.ProviderErrorCode != tc.code || a.Diagnostics.ProviderErrorMessage != tc.message {
					t.Fatalf("HTTP diagnostics=%+v attempt=%+v", a.Diagnostics, a)
				}
			})
		}
	}
}

func TestProviderErrorDetailsBoundedStandardFields(t *testing.T) {
	nested := `{"error":{"message":"nested CPA failure","code":"internal_server_error"}}`
	encoded, _ := json.Marshal(nested)
	messageEncoded, _ := json.Marshal(map[string]any{"error": map[string]any{"message": nested}})
	prefixedEncoded, _ := json.Marshal(map[string]any{"error": map[string]any{"message": "upstream returned 503: " + nested}})
	for _, tc := range []struct {
		name, body, code, message string
	}{
		{"CPA", cpaAuthUnavailableBody, "internal_server_error", cpaAuthUnavailableMessage},
		{"nested envelope string", string(encoded), "internal_server_error", "nested CPA failure"},
		{"nested message string", string(messageEncoded), "internal_server_error", "nested CPA failure"},
		{"prefixed nested message", string(prefixedEncoded), "internal_server_error", "nested CPA failure"},
		{"OAuth", `{"error":"invalid_request","error_description":"No matching credentials"}`, "invalid_request", "No matching credentials"},
		{"standard alternate message", `{"code":503,"error_message":"No active upstream"}`, "503", "No active upstream"},
		{"unknown code precedence", `{"error":{"code":"sensitive-code","type":"server_error","message":"No active upstream"}}`, "unknown", "No active upstream"},
		{"arbitrary details", `{"error":{"details":{"message":"do not save"},"prompt":"do not save"}}`, "unknown", ""},
		{"message object", `{"error":{"message":{"prompt":"do not save"}}}`, "unknown", ""},
		{"nested arbitrary object", `{"error":{"message":"{\"prompt\":\"do not save\"}"}}`, "unknown", ""},
		{"HTML body", `<html><body>private credentials</body></html>`, "unknown", ""},
		{"HTML JSON message", `{"error":{"message":"<html>private credentials</html>"}}`, "unknown", ""},
		{"truncated JSON", `{"error":{"message":"partial token`, "unknown", ""},
		{"bare JSON string", `"arbitrary body"`, "unknown", ""},
		{"array body", `[{"message":"arbitrary body"}]`, "unknown", ""},
		{"oversized valid body", `{"error":{"message":"` + strings.Repeat("x", maxProviderErrorBodyBytes) + `"}}`, "unknown", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, message := providerErrorDetails([]byte(tc.body), "")
			if code != tc.code || message != tc.message {
				t.Fatalf("code=%q message=%q want code=%q message=%q", code, message, tc.code, tc.message)
			}
		})
	}
	var attempt AttemptLog
	captureProviderHTTPError(&attempt, http.Header{"Content-Type": {"text/html"}}, []byte(cpaAuthUnavailableBody), "")
	if attempt.Diagnostics != nil {
		t.Fatal("HTML Content-Type was accepted as diagnostics")
	}
}

func TestProviderErrorMessageRedactionAndTruncation(t *testing.T) {
	secret := "current-provider-credential-abc123"
	message := "auth unavailable; " + secret + "; Bearer opaque-bearer-credential; Basic dXNlcjpwYXNz; token=opaque-token; password: 'opaque password'; api_key=opaque-key; sk-proj-synthetic-key; sk-ant-api03-synthetic-key; AIzaSyntheticGoogleCredential123; ghp_syntheticGithubCredential; eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.signature; https://alice:opaque-userinfo@example.test/v1?model=claude&api_key=opaque-query&%74oken=opaque-query-token#access_token=fragment-secret"
	message += "\x00\x01\x1b\u202e; readable diagnostic"
	body, _ := json.Marshal(map[string]any{"error": map[string]any{"message": message, "details": "never-save-details", "prompt": "never-save-prompt"}})
	_, got := providerErrorDetails(body, secret)
	for _, forbidden := range []string{secret, "opaque-", "opaque password", "dXNlcjpwYXNz", "sk-proj-synthetic", "sk-ant-api03", "AIzaSynthetic", "ghp_synthetic", "eyJhbGci", "fragment-secret", "never-save", "alice"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("credential/detail survived redaction: %q contains %q", got, forbidden)
		}
	}
	if !strings.Contains(got, "[redacted]") || !strings.Contains(got, "model=claude") || !strings.Contains(got, "readable diagnostic") {
		t.Fatalf("safe useful diagnostic missing: %q", got)
	}
	for _, r := range got {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
			t.Fatalf("control character retained: %q", got)
		}
	}
	// Sanitize the complete field before shortening: the known key starts before
	// the persisted limit and ends beyond it, so a prefix must never survive.
	long := strings.Repeat("x", maxProviderErrorMessageBytes-8) + secret + strings.Repeat("汉", 200)
	longBody, _ := json.Marshal(map[string]any{"error": map[string]any{"message": long}})
	_, got = providerErrorDetails(longBody, secret)
	if len(got) > maxProviderErrorMessageBytes || !utf8.ValidString(got) || !strings.HasSuffix(got, "…") || strings.Contains(got, "current-provider") {
		t.Fatalf("unsafe truncation: bytes=%d message=%q", len(got), got)
	}
	// The HTTP read limit can cut a JSON string/credential. No fragment is saved.
	truncated := []byte(`{"error":{"message":"` + strings.Repeat("x", maxProviderErrorBodyBytes) + secret + `"}}`)
	_, got = providerErrorDetails(truncated[:maxProviderErrorBodyBytes+1], secret)
	if got != "" {
		t.Fatal("truncated oversized body produced a partial diagnostic")
	}
	encodedBody := []byte(`{"error":{"message":"failed https://provider.example/?q=opaque%2fcredential%2b"}}`)
	_, got = providerErrorDetails(encodedBody, "opaque/credential+")
	if strings.Contains(strings.ToLower(got), "opaque") || !strings.Contains(got, "redacted") {
		t.Fatalf("lowercase URL-encoded known key survived: %q", got)
	}
}

func TestProviderErrorAdapterMessagesRemainAdministratorOnly(t *testing.T) {
	secret := "opaque-provider-credential"
	body := []byte(`{"type":"error","error":{"code":"internal_server_error","message":"No active auth; opaque-provider-credential; Bearer opaque-bearer","prompt":"never-save-prompt"}}`)
	for _, adapter := range []Adapter{NewOpenAIAdapter(), NewAnthropicAdapter(), NewGeminiAdapter()} {
		for _, stream := range []bool{false, true} {
			t.Run(adapter.Protocol()+map[bool]string{true: "/SSE", false: "/HTTP200"}[stream], func(t *testing.T) {
				route := Route{ProviderAPIKey: secret}
				var err error
				if stream {
					_, _, _, _, _, err = adapter.NewStreamDecoder(route, ChatRequest{}, strings.NewReader("data: "+string(body)+"\n\n")).Next()
				} else {
					_, _, _, err = adapter.DecodeChatResponse(route, ChatRequest{}, body)
				}
				var providerErr *providerStreamError
				if !errors.As(err, &providerErr) || providerErr.code != "internal_server_error" || providerErr.message != "No active auth; [redacted]; Bearer [redacted]" || strings.Contains(err.Error(), "No active auth") {
					t.Fatalf("provider error=%+v err=%v", providerErr, err)
				}
				var attempt AttemptLog
				returned := failAttempt(&attempt, context.Background(), nil, err, "stream")
				if strings.Contains(attempt.SafeError, "No active auth") || strings.Contains(returned.Error(), "No active auth") || attempt.Diagnostics.ProviderErrorMessage != providerErr.message {
					t.Fatalf("unsafe public summary or lost detail: %+v %v", attempt, returned)
				}
			})
		}
	}
}

func TestProviderErrorDiagnosticsDoNotReachPublicResponses(t *testing.T) {
	for _, mode := range []string{"HTTP", "HTTP_stream", "JSON200", "SSE_before_output", "SSE_after_output"} {
		t.Run(mode, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(mode, "SSE") {
					w.Header().Set("Content-Type", "text/event-stream")
					if mode == "SSE_after_output" {
						_, _ = io.WriteString(w, "data: "+diagnosticPartial+"\n\n")
					}
					_, _ = io.WriteString(w, "data: "+cpaAuthUnavailableBody+"\n\n")
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if strings.HasPrefix(mode, "HTTP") {
					w.WriteHeader(503)
				}
				_, _ = io.WriteString(w, cpaAuthUnavailableBody)
			}))
			defer up.Close()
			store := testStore(t)
			key, _ := seedGateway(t, store, up.URL+"/one/v1", up.URL+"/two/v1")
			app := testServer(t, store)
			stream := mode == "HTTP_stream" || strings.HasPrefix(mode, "SSE")
			body := []byte(`{"model":"general-chat","stream":` + map[bool]string{false: "false", true: "true"}[stream] + `,"messages":[{"role":"user","content":"hi"}]}`)
			w := request(app.Handler(), http.MethodPost, "/v1/chat/completions", "api.example.invalid", key.DisplayPrefix, body)
			if strings.Contains(w.Body.String(), "auth_unavailable") || strings.Contains(w.Body.String(), "antigravity") || strings.Contains(w.Body.String(), "upstream_message") {
				t.Fatalf("administrator detail leaked publicly: %s", w.Body.String())
			}
			if mode == "SSE_after_output" {
				if w.Code != 200 || !strings.Contains(w.Body.String(), "stream_interrupted") || !strings.Contains(w.Body.String(), diagnosticMessage("upstream_provider_error")) {
					t.Fatalf("public SSE failure behavior changed: status=%d body=%s", w.Code, w.Body.String())
				}
			} else {
				wantStatus := http.StatusBadGateway
				if strings.HasPrefix(mode, "HTTP") {
					wantStatus = http.StatusServiceUnavailable
				}
				if w.Code != wantStatus || !strings.Contains(w.Body.String(), "all_routes_failed") {
					t.Fatalf("public API failure behavior changed: status=%d want=%d body=%s", w.Code, wantStatus, w.Body.String())
				}
			}
			var raw string
			if err := store.DB().QueryRow(`SELECT attempts_json FROM request_logs WHERE id=?`, w.Header().Get("X-Request-ID")).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var attempts []AttemptLog
			if err := json.Unmarshal([]byte(raw), &attempts); err != nil || len(attempts) == 0 {
				t.Fatalf("invalid stored attempts: err=%v raw=%s", err, raw)
			}
			if attempts[0].Diagnostics.ProviderErrorMessage != cpaAuthUnavailableMessage || requestDiagnostics(attempts).ProviderErrorMessage != cpaAuthUnavailableMessage {
				t.Fatalf("administrator diagnostic not retained: %s", raw)
			}
		})
	}
}

func TestProviderErrorRequestProjectionDoesNotMisattributePreviousFailure(t *testing.T) {
	attempts := []AttemptLog{{Diagnostics: &AttemptDiagnostics{Version: 1, ErrorCode: "upstream_http_error", ErrorStage: "headers", ErrorSource: "upstream", ProviderErrorCode: "internal_server_error", ProviderErrorMessage: cpaAuthUnavailableMessage, UpstreamRequestID: "up-123"}}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	finalizeDiagnostics(attempts, classifyDiagnostic(ctx, nil, ctx.Err(), "prepare"))
	d := requestDiagnostics(attempts)
	if d.ErrorCode != "downstream_closed" || d.ProviderErrorMessage != "" || d.ProviderErrorCode != "" || d.UpstreamRequestID != "" || attempts[0].Diagnostics.ProviderErrorMessage != cpaAuthUnavailableMessage {
		t.Fatalf("request/attempt cause mixed: projection=%+v attempt=%+v", d, attempts[0].Diagnostics)
	}
}

package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type nativeResponsesRoundTripFunc func(*http.Request) (*http.Response, error)

func (f nativeResponsesRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Cache a synthetic transport under the production timeout key. No socket,
// credentials, or real provider is involved in these tests.
func nativeResponsesTestGateway(t *testing.T, fn nativeResponsesRoundTripFunc) (*Gateway, Route) {
	t.Helper()
	g := &Gateway{store: testStore(t), clients: map[string]*http.Client{}, timeoutUnit: time.Millisecond}
	route := Route{ID: 71, ProviderID: 7, Alias: "native", ProviderName: "fixture", ProviderBaseURL: "https://provider.invalid/v1", ProviderAPIKey: "fixture-provider-secret"}
	to := g.routeTimeouts(context.Background(), route)
	g.httpClient(to.Connect).Transport = fn
	return g, route
}

func nativeResponsesTestResponse(body string, stream bool) *http.Response {
	contentType := "application/json"
	if stream {
		contentType = "text/event-stream"
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{contentType}}, Body: io.NopCloser(strings.NewReader(body))}
}

func TestNativeResponsesTransportPreservesJSONAndUsesFreshCredentials(t *testing.T) {
	requestBody := `{"model":"upstream-native","input":[{"type":"item_reference","id":"item_1"},{"type":"future_input","opaque":{"a":1}}],"future_flag":true}`
	responseBody := " {\n  \"id\":\"resp_native\",\"object\":\"response\",\"status\":\"completed\",\"output\":[{\"type\":\"reasoning\",\"encrypted_content\":\"opaque+/=\"},{\"type\":\"future_item\",\"nested\":{\"x\":1}}],\"usage\":{\"input_tokens\":9,\"output_tokens\":13,\"output_tokens_details\":{\"reasoning_tokens\":7}}\n}\n"
	calls := 0
	g, route := nativeResponsesTestGateway(t, func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != http.MethodPost || r.URL.String() != "https://provider.invalid/v1/responses?include%5B%5D=reasoning.encrypted_content" {
			t.Errorf("wrong native endpoint: %s %s", r.Method, r.URL)
		}
		raw, _ := io.ReadAll(r.Body)
		if string(raw) != requestBody {
			t.Errorf("native input was changed: %s", raw)
		}
		if r.Header.Get("Authorization") != "Bearer fixture-provider-secret" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Unapproved") != "" {
			t.Errorf("header isolation failed: %#v", r.Header)
		}
		if r.Header.Get("OpenAI-Beta") != "responses=experimental" {
			t.Errorf("curated native header lost: %#v", r.Header)
		}
		return nativeResponsesTestResponse(responseBody, false), nil
	})
	w := httptest.NewRecorder()
	remembered := false
	result := g.executeNativeResponses(context.Background(), w, route, http.MethodPost, "responses", "include%5B%5D=reasoning.encrypted_content", []byte(requestBody), false, http.Header{"Authorization": []string{"Bearer incoming"}, "Cookie": []string{"session=private"}, "X-Unapproved": []string{"ignored"}, "Openai-Beta": []string{"responses=experimental"}}, func(_ context.Context, raw json.RawMessage) error {
		if w.Body.Len() != 0 {
			t.Error("object was forwarded before ownership registration")
		}
		if string(raw) != responseBody {
			t.Errorf("registration lost raw object: %s", raw)
		}
		remembered = true
		return nil
	})
	if result.Err != nil || !result.Committed || !remembered || calls != 1 || w.Body.String() != responseBody || result.Attempt.Status != "success" {
		t.Fatalf("result=%+v remembered=%v calls=%d body=%s", result, remembered, calls, w.Body.String())
	}
	if result.Usage.InputTokens == nil || *result.Usage.InputTokens != 9 || result.Usage.OutputTokens == nil || *result.Usage.OutputTokens != 13 || result.Usage.ReasoningTokens == nil || *result.Usage.ReasoningTokens != 7 || result.Usage.Quality != "real" {
		t.Fatalf("wrong native usage: %+v", result.Usage)
	}
}

func TestNativeResponsesTransportOpaqueSSEFramesPreserved(t *testing.T) {
	frames := ": keepalive\r\nid: opaque-id\r\nretry: 900\r\nx-future: keep me\r\nevent: response.created\r\ndata: {\"type\":\"response.created\",\r\ndata: \"response\":{\"id\":\"resp_native\",\"object\":\"response\",\"status\":\"in_progress\"}}\r\n\r\n" +
		"event: future.provider.event\ndata: {\"type\":\"future.provider.event\",\"opaque\":[{\"type\":\"compaction\",\"encrypted_content\":\"opaque+/=\"}]}\n\n" +
		"event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"type\":\"future_tool\",\"arguments\":\"{\\\"a\\\":1}\"}}\n\n" +
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_native\",\"status\":\"completed\",\"usage\":{\"input_tokens\":11,\"output_tokens\":3}}}\n\n"
	calls := 0
	g, route := nativeResponsesTestGateway(t, func(r *http.Request) (*http.Response, error) {
		calls++
		return nativeResponsesTestResponse(frames, true), nil
	})
	w := httptest.NewRecorder()
	registeredCreated := false
	result := g.executeNativeResponses(context.Background(), w, route, http.MethodPost, "responses", "", []byte(`{"stream":true}`), true, nil, func(_ context.Context, raw json.RawMessage) error {
		var object map[string]json.RawMessage
		_ = json.Unmarshal(raw, &object)
		if nativeResponsesString(object["object"]) == "response" {
			if w.Body.Len() != 0 {
				t.Error("created event preceded durable registration")
			}
			registeredCreated = true
		}
		return nil
	})
	if result.Err != nil || !result.Committed || !registeredCreated || calls != 1 || w.Body.String() != frames {
		t.Fatalf("result=%+v registered=%v calls=%d\nwant=%q\ngot=%q", result, registeredCreated, calls, frames, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "[DONE]") || strings.Contains(w.Body.String(), "chat.completion") {
		t.Fatal("native stream was converted")
	}
	if result.Usage.InputTokens == nil || *result.Usage.InputTokens != 11 || !result.Attempt.Diagnostics.Stream.TerminalReceived || result.Attempt.Diagnostics.Stream.ProgressEvents != 1 {
		t.Fatalf("wrong native stream evidence: %+v usage=%+v", result.Attempt.Diagnostics.Stream, result.Usage)
	}
}

func TestNativeResponsesOwnershipFailurePreventsForwarding(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint(stream), func(t *testing.T) {
			raw := `{"id":"resp_unregistered","object":"response","status":"completed"}`
			if stream {
				raw = "event: response.created\ndata: {\"type\":\"response.created\",\"response\":" + raw + "}\n\n"
			}
			g, route := nativeResponsesTestGateway(t, func(r *http.Request) (*http.Response, error) { return nativeResponsesTestResponse(raw, stream), nil })
			w := httptest.NewRecorder()
			result := g.executeNativeResponses(context.Background(), w, route, http.MethodPost, "responses", "", nil, stream, nil, func(context.Context, json.RawMessage) error {
				return errors.New("database unavailable, private internal detail")
			})
			if result.Err == nil || result.Committed || w.Body.Len() != 0 {
				t.Fatalf("registration failure forwarded native object: %+v body=%s", result, w.Body.String())
			}
			if strings.Contains(result.Err.Error(), "private internal detail") {
				t.Fatal("ownership failure exposed internal detail")
			}
		})
	}
}

func TestNativeResponsesTerminalFailurePreservesShapeAndSanitizesOnlyError(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, status := range []string{"failed", "incomplete"} {
			t.Run(fmt.Sprintf("%t/%s", stream, status), func(t *testing.T) {
				native := `{"id":"resp_native","status":"` + status + `","output":[ { "type":"future_item", "opaque":"bytes+/=", "message":"leave output alone" } ],"error":{"code":"invalid_request_error","message":"credential fixture-provider-secret denied"},"usage":{"input_tokens":5,"output_tokens":2}}`
				raw := native
				if stream {
					raw = "id: opaque\nevent: response." + status + "\nx-unknown: preserve\ndata: {\"type\":\"response." + status + "\",\"response\":" + native + "}\n\n"
				}
				calls := 0
				g, route := nativeResponsesTestGateway(t, func(r *http.Request) (*http.Response, error) {
					calls++
					return nativeResponsesTestResponse(raw, stream), nil
				})
				w := httptest.NewRecorder()
				result := g.executeNativeResponses(context.Background(), w, route, http.MethodPost, "responses", "", nil, stream, nil, nil)
				if result.Err == nil || !result.Committed || w.Code != 200 || result.Attempt.Status != "failed" || calls != 1 {
					t.Fatalf("failure native shape/status/retry wrong: %+v calls=%d", result, calls)
				}
				if strings.Contains(w.Body.String(), route.ProviderAPIKey) || strings.Contains(result.Attempt.Diagnostics.ProviderErrorMessage, route.ProviderAPIKey) {
					t.Fatal("provider credential leaked")
				}
				if !strings.Contains(w.Body.String(), `[ { "type":"future_item", "opaque":"bytes+/=", "message":"leave output alone" } ]`) {
					t.Fatalf("opaque item changed: %s", w.Body.String())
				}
				if !strings.Contains(w.Body.String(), `"status":"`+status+`"`) || result.Usage.OutputTokens == nil || *result.Usage.OutputTokens != 2 {
					t.Fatalf("native failure envelope/usage lost: %s %+v", w.Body.String(), result.Usage)
				}
			})
		}
	}
}

func TestNativeResponsesTransportHTTPFailureRemainsUncommitted(t *testing.T) {
	g, route := nativeResponsesTestGateway(t, func(r *http.Request) (*http.Response, error) {
		response := nativeResponsesTestResponse(`{"error":{"code":"invalid_api_key","message":"fixture-provider-secret is invalid"}}`, false)
		response.StatusCode = http.StatusUnauthorized
		return response, nil
	})
	w := httptest.NewRecorder()
	result := g.executeNativeResponses(context.Background(), w, route, http.MethodPost, "responses", "", nil, false, nil, nil)
	if result.Err == nil || result.Committed || result.HTTPStatus != 401 || w.Body.Len() != 0 || result.Attempt.Diagnostics.ErrorCode != "upstream_auth_error" {
		t.Fatalf("unexpected HTTP failure: %+v body=%s", result, w.Body.String())
	}
	if strings.Contains(result.Attempt.Diagnostics.ProviderErrorMessage, route.ProviderAPIKey) {
		t.Fatal("HTTP diagnostics exposed provider secret")
	}
}

func TestNativeResponsesFrameReaderPreservesAllLineEndingsAndBounds(t *testing.T) {
	for _, ending := range []string{"\n", "\r\n", "\r"} {
		frame := ": comment" + ending + "id: abc" + ending + "data: {\"a\":" + ending + "data: 1}" + ending + ending
		reader := bufio.NewReader(strings.NewReader(frame + "data: next" + ending + ending))
		got, err := readNativeResponsesFrame(reader, len(frame))
		if err != nil || string(got) != frame {
			t.Fatalf("line endings changed: got=%q err=%v", got, err)
		}
		data, _ := nativeResponsesFrameData(got)
		if string(data) != "{\"a\":\n1}" {
			t.Fatalf("multiline data wrong: %q", data)
		}
	}
	got, err := readNativeResponsesFrame(bufio.NewReader(strings.NewReader("data: "+strings.Repeat("x", 1024)+"\n\n")), 128)
	if err == nil || got != nil {
		t.Fatalf("oversized partial frame escaped: bytes=%d err=%v", len(got), err)
	}
}

func TestNativeResponsesUsageNeverEstimatesAndProgressRejectsMetadata(t *testing.T) {
	for _, raw := range []string{`{}`, `{"usage":null}`, `{"usage":{"input_tokens":-1,"output_tokens":-2}}`, `{"output_text":"long text"}`} {
		var object map[string]json.RawMessage
		_ = json.Unmarshal([]byte(raw), &object)
		u := nativeResponsesUsage(object)
		if u.Quality != "unknown" || u.InputTokens != nil || u.OutputTokens != nil {
			t.Fatalf("invented native usage: %s %+v", raw, u)
		}
	}
	for _, event := range []string{"response.created", "response.queued", "response.in_progress", "future.keepalive"} {
		if nativeResponsesProgress(event, map[string]json.RawMessage{"delta": json.RawMessage(`""`)}) {
			t.Errorf("metadata extended watchdog: %s", event)
		}
	}
	if nativeResponsesProgress("response.output_text.delta", map[string]json.RawMessage{"delta": json.RawMessage(`""`)}) || !nativeResponsesProgress("response.function_call_arguments.delta", map[string]json.RawMessage{"delta": json.RawMessage(`"{"`)}) {
		t.Fatal("delta semantic progress wrong")
	}
}

type nativeResponsesBlockingBody struct {
	once   sync.Once
	closed chan struct{}
}

func (b *nativeResponsesBlockingBody) Read([]byte) (int, error) {
	<-b.closed
	return 0, io.ErrClosedPipe
}
func (b *nativeResponsesBlockingBody) Close() error {
	b.once.Do(func() { close(b.closed) })
	return nil
}

func TestNativeResponsesCancellationClosesPendingReader(t *testing.T) {
	body := &nativeResponsesBlockingBody{closed: make(chan struct{})}
	ready := make(chan struct{})
	g, route := nativeResponsesTestGateway(t, func(r *http.Request) (*http.Response, error) {
		close(ready)
		response := nativeResponsesTestResponse("", true)
		response.Body = body
		return response, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan nativeResponsesResult, 1)
	go func() {
		done <- g.executeNativeResponses(ctx, httptest.NewRecorder(), route, http.MethodPost, "responses", "", nil, true, nil, nil)
	}()
	<-ready
	cancel()
	select {
	case result := <-done:
		if result.Err == nil || result.Committed || result.Attempt.Diagnostics.ErrorCode != "downstream_closed" {
			t.Fatalf("pending read cancellation wrong: %+v", result)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled native reader was not closed")
	}
}

func TestNativeResponsesRouteDeadlineClosesPendingReader(t *testing.T) {
	body := &nativeResponsesBlockingBody{closed: make(chan struct{})}
	g, route := nativeResponsesTestGateway(t, func(r *http.Request) (*http.Response, error) {
		response := nativeResponsesTestResponse("", true)
		response.Body = body
		return response, nil
	})
	limit := 75
	route.TotalTimeoutSec = &limit
	done := make(chan nativeResponsesResult, 1)
	go func() {
		done <- g.executeNativeResponses(context.Background(), httptest.NewRecorder(), route, http.MethodPost, "responses", "", nil, true, nil, nil)
	}()
	select {
	case result := <-done:
		if result.Err == nil || result.Committed {
			t.Fatalf("phase timeout did not fail safely: %+v", result)
		}
		code := result.Attempt.Diagnostics.ErrorCode
		if code != "upstream_max_duration_timeout" || safeClientError(result.Err) != "upstream_timeout" {
			t.Fatalf("phase timeout lost cause: %+v", result)
		}
	case <-time.After(time.Second):
		t.Fatal("phase timeout did not close pending native reader")
	}
}

type nativeResponsesFailWriter struct {
	headers http.Header
	status  int
	writes  int
}

func (w *nativeResponsesFailWriter) Header() http.Header    { return w.headers }
func (w *nativeResponsesFailWriter) WriteHeader(status int) { w.status = status }
func (w *nativeResponsesFailWriter) Write([]byte) (int, error) {
	w.writes++
	return 0, io.ErrClosedPipe
}

func TestNativeResponsesDownstreamFailureIsCommittedAndNeverReplayed(t *testing.T) {
	calls := 0
	frames := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_native\",\"status\":\"in_progress\"}}\n\nevent: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_native\",\"status\":\"completed\"}}\n\n"
	g, route := nativeResponsesTestGateway(t, func(r *http.Request) (*http.Response, error) {
		calls++
		return nativeResponsesTestResponse(frames, true), nil
	})
	w := &nativeResponsesFailWriter{headers: http.Header{}}
	result := g.executeNativeResponses(context.Background(), w, route, http.MethodPost, "responses", "", nil, true, nil, nil)
	if result.Err == nil || !result.Committed || w.status != http.StatusOK || w.writes != 1 || calls != 1 || result.Attempt.Diagnostics.ErrorCode != "downstream_write_failed" {
		t.Fatalf("downstream failure replay/commit wrong: %+v writes=%d calls=%d", result, w.writes, calls)
	}
}

func TestNativeResponsesMissingTerminalPreservesFramesWithoutFabrication(t *testing.T) {
	frames := "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"visible\"}\n\n"
	calls := 0
	g, route := nativeResponsesTestGateway(t, func(r *http.Request) (*http.Response, error) {
		calls++
		return nativeResponsesTestResponse(frames, true), nil
	})
	w := httptest.NewRecorder()
	result := g.executeNativeResponses(context.Background(), w, route, http.MethodPost, "responses", "", nil, true, nil, nil)
	if result.Err == nil || !result.Committed || calls != 1 || w.Body.String() != frames || result.Attempt.Diagnostics.ErrorCode != "upstream_missing_terminal" {
		t.Fatalf("incomplete native stream was changed/replayed: %+v calls=%d body=%q", result, calls, w.Body.String())
	}
}

func TestNativeResponsesSanitizerLeavesUnrelatedOpaqueBytes(t *testing.T) {
	raw := []byte(` { "type":"error", "message":"Bearer fixture-provider-secret denied", "response":{"error":{"message":"fixture-provider-secret"},"output":[{"message":"do not edit","opaque": "a+/="}]}, "future": {"message":"leave alone"} } `)
	got := nativeResponsesSanitizeErrors(raw, "fixture-provider-secret")
	if bytes.Contains(got, []byte("fixture-provider-secret")) || !json.Valid(got) {
		t.Fatalf("unsafe error sanitization: %s", got)
	}
	if !bytes.Contains(got, []byte(`"output":[{"message":"do not edit","opaque": "a+/="}]`)) || !bytes.Contains(got, []byte(`"future": {"message":"leave alone"}`)) {
		t.Fatalf("opaque native fields changed: %s", got)
	}
}

func TestNativeResponsesMalformedSuccessEnvelopeNeverCommits(t *testing.T) {
	var payload string
	g, route := nativeResponsesTestGateway(t, func(r *http.Request) (*http.Response, error) { return nativeResponsesTestResponse(payload, false), nil })
	for _, fixture := range []struct{ method, resource, raw string }{
		{http.MethodPost, "responses", `{}`},
		{http.MethodPost, "responses", `{"id":"resp_native"}`},
		{http.MethodGet, "responses/resp_native", `{"status":"completed"}`},
		{http.MethodPost, "responses/resp_native/cancel", `{"id":"resp_native","status":"unknown"}`},
		{http.MethodPost, "responses", `{"id":"resp_native","status":"completed","object":"chat.completion"}`},
		{http.MethodPost, "responses", `{"id":"../unsafe","status":"completed"}`},
		{http.MethodPost, "responses/compact", `{}`},
		{http.MethodPost, "responses/input_tokens", `{"input_tokens":null}`},
		{http.MethodGet, "responses/resp_native/input_items", `{"data":null}`},
		{http.MethodPost, "conversations", `{}`},
		{http.MethodGet, "conversations/conv_native/items/item_native", `{"id":"item_native"}`},
	} {
		t.Run(fixture.resource+fixture.raw, func(t *testing.T) {
			payload = fixture.raw
			w := httptest.NewRecorder()
			remembered := false
			result := g.executeNativeResponses(context.Background(), w, route, fixture.method, fixture.resource, "", nil, false, nil, func(context.Context, json.RawMessage) error { remembered = true; return nil })
			if result.Err == nil || result.Committed || w.Body.Len() != 0 || remembered || result.Attempt.Status == "success" || result.Attempt.Diagnostics.ErrorCode != "upstream_invalid_response" {
				t.Fatalf("malformed native success accepted: %+v remembered=%v body=%s", result, remembered, w.Body.String())
			}
		})
	}
}

func TestNativeResponsesEndpointEnvelopesPreserveExtensions(t *testing.T) {
	for _, fixture := range []struct{ method, resource, raw string }{
		{http.MethodPost, "responses", `{"id":"resp_native","status":"queued","future":{"a":1}}`},
		{http.MethodGet, "responses/resp_native", `{"id":"resp_native","status":"completed","object":"response"}`},
		{http.MethodPost, "responses/resp_native/cancel", `{"id":"resp_native","status":"cancelled"}`},
		{http.MethodPost, "responses/compact", `{"id":"resp_compact","object":"response.compaction","output":[{"type":"future_compaction","opaque":"+/="}]}`},
		{http.MethodPost, "responses/input_tokens", `{"object":"response.input_tokens","input_tokens":0,"future":true}`},
		{http.MethodGet, "responses/resp_native/input_items", `{"object":"list","data":[{"type":"future_item"}],"has_more":false}`},
		{http.MethodPost, "conversations", `{"id":"conv_native","object":"conversation","future":{"a":1}}`},
		{http.MethodGet, "conversations/conv_native/items", `{"object":"list","data":[],"has_more":false}`},
		{http.MethodGet, "conversations/conv_native/items/item_native", `{"id":"item_native","type":"future_item","opaque":"+/="}`},
		{http.MethodDelete, "responses/resp_native", `{"id":"resp_native","object":"response.deleted","deleted":true}`},
		{http.MethodDelete, "conversations/conv_native", `{"id":"conv_native","object":"conversation.deleted","deleted":true}`},
	} {
		var root map[string]json.RawMessage
		if json.Unmarshal([]byte(fixture.raw), &root) != nil {
			t.Fatal("bad fixture")
		}
		if err := nativeResponsesValidateEnvelope(fixture.method, fixture.resource, root); err != nil {
			t.Errorf("valid endpoint envelope rejected: %s %s err=%v", fixture.resource, fixture.raw, err)
		}
	}
}

func TestNativeResponsesMalformedKnownSSEEnvelopeNeverCommits(t *testing.T) {
	var payload string
	g, route := nativeResponsesTestGateway(t, func(r *http.Request) (*http.Response, error) { return nativeResponsesTestResponse(payload, true), nil })
	for _, fixture := range []struct{ event, raw string }{
		{"response.created", `{}`},
		{"response.created", `{"type":"response.created","response":{"status":"in_progress"}}`},
		{"response.created", `{"type":"response.created","response":{"id":"resp_native"}}`},
		{"response.created", `{"type":"response.created","response":{"id":"resp_native","status":"failed"}}`},
		{"response.completed", `{"type":"response.completed"}`},
		{"response.completed", `{"type":"response.completed","response":null}`},
		{"response.completed", `{"type":"response.completed","response":{"status":"completed"}}`},
		{"response.completed", `{"type":"response.completed","response":{"id":"resp_native","status":"in_progress"}}`},
		{"response.failed", `{"type":"response.failed","response":{"id":"resp_native","status":"completed"}}`},
		{"response.incomplete", `{"type":"response.incomplete","response":{"id":"resp_native","status":"failed"}}`},
		{"response.completed", `{"type":"future.event","response":{"id":"resp_native","status":"completed"}}`},
		{"response.completed", `not JSON`},
	} {
		t.Run(fixture.event+fixture.raw, func(t *testing.T) {
			payload = "event: " + fixture.event + "\ndata: " + fixture.raw + "\n\n"
			w := httptest.NewRecorder()
			remembered := false
			result := g.executeNativeResponses(context.Background(), w, route, http.MethodPost, "responses", "", nil, true, nil, func(context.Context, json.RawMessage) error { remembered = true; return nil })
			if result.Err == nil || result.Committed || remembered || w.Body.Len() != 0 || result.Attempt.Status == "success" || result.Attempt.Diagnostics.ErrorCode != "upstream_invalid_response" {
				t.Fatalf("malformed known native event accepted: %+v remembered=%v body=%s", result, remembered, w.Body.String())
			}
		})
	}
}

func TestNativeResponsesOwnershipFailureAfterCreatedCannotInventCompletion(t *testing.T) {
	created := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_native\",\"status\":\"in_progress\"}}\n\n"
	completed := "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_native\",\"status\":\"completed\"}}\n\n"
	g, route := nativeResponsesTestGateway(t, func(r *http.Request) (*http.Response, error) {
		return nativeResponsesTestResponse(created+completed, true), nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := httptest.NewRecorder()
	calls := 0
	result := g.executeNativeResponses(ctx, w, route, http.MethodPost, "responses", "", nil, true, nil, func(context.Context, json.RawMessage) error {
		calls++
		if calls == 2 {
			cancel()
			return errors.New("ownership registration unavailable")
		}
		return nil
	})
	if result.Err == nil || !result.Committed || calls != 2 || w.Body.String() != created || result.Attempt.Status != "failed" || result.Attempt.Diagnostics.Stream.CompletionForwarded {
		t.Fatalf("ownership failure fabricated native completion: %+v calls=%d body=%s", result, calls, w.Body.String())
	}
}

func TestNativeResponsesWaitsForHeadersWithoutFailoverBudget(t *testing.T) {
	for _, stream := range []bool{true, false} {
		g, route := nativeResponsesTestGateway(t, func(r *http.Request) (*http.Response, error) {
			if !idleFixtureWait(r.Context(), 45*time.Millisecond) {
				return nil, r.Context().Err()
			}
			response := `{"id":"resp_delayed","status":"completed","output":[]}`
			if stream {
				response = "data: {\"type\":\"response.completed\",\"response\":" + response + "}\n\n"
			}
			return nativeResponsesTestResponse(response, stream), nil
		})
		failover := 5
		route.FirstTokenTimeoutSec = &failover
		result := g.executeNativeResponses(context.Background(), httptest.NewRecorder(), route, http.MethodPost, "responses", "", nil, stream, nil, nil)
		if result.Err != nil || !result.Committed || result.Attempt.Status != "success" {
			t.Fatalf("stream=%v result=%+v", stream, result)
		}
	}
}

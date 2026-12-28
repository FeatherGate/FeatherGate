package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestFixOpenAIMessageAndToolExtensionRoundTrip(t *testing.T) {
	in := auditRequest(t, `{"model":"m","messages":[{"role":"assistant","reasoning_content":"plan","provider_metadata":{"sequence":9007199254740993},"tool_calls":[{"id":"c","type":"function","extra":{"signature":"opaque"},"function":{"name":"f","arguments":"{}","provider_field":true}}]}]}`)
	req, _, err := NewOpenAIAdapter().BuildChatRequest(context.Background(), Route{UpstreamModel: "up"}, in)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(req.Body)
	for _, want := range []string{`"reasoning_content":"plan"`, `"sequence":9007199254740993`, `"signature":"opaque"`, `"provider_field":true`} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("lost extension %s in %s", want, b)
		}
	}
	// Typed fields always override opaque extensions, even for internally built values.
	in.Messages[0].Extensions["role"] = json.RawMessage(`"system"`)
	b, err = json.Marshal(in.Messages[0])
	if err != nil || !strings.Contains(string(b), `"role":"assistant"`) {
		t.Fatalf("typed role was overwritten: %s %v", b, err)
	}
}

func TestFixPassthroughDoesNotUndoMediaNormalization(t *testing.T) {
	in := auditRequest(t, `{"model":"m","messages":[{"role":"user","custom_metadata":{"x":true},"content":[{"type":"input_image","image_url":"data:image/png;base64,`+testPNGBase64+`"}]}]}`)
	req, _, err := NewOpenAIAdapter().BuildChatRequest(context.Background(), Route{UpstreamModel: "up"}, in)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(req.Body)
	if strings.Contains(string(b), `"input_image"`) || !strings.Contains(string(b), `"image_url":{"url":`) || !strings.Contains(string(b), `"custom_metadata"`) {
		t.Fatalf("normalization/extensions broken: %s", b)
	}
}

func TestFixNativeAdaptersRejectSemanticLoss(t *testing.T) {
	for _, a := range []Adapter{NewAnthropicAdapter(), NewGeminiAdapter()} {
		for _, field := range []string{`"response_format":{"type":"json_object"}`, `"seed":42`, `"logprobs":true`, `"n":2`, `"future_constraint":{"strict":true}`, `"stream_options":{"future_constraint":true}`} {
			t.Run(a.Protocol()+field, func(t *testing.T) {
				in := auditRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}],`+field+`}`)
				if _, _, err := a.BuildChatRequest(context.Background(), Route{UpstreamModel: "model"}, in); err == nil {
					t.Fatal("unsupported semantics silently accepted")
				}
			})
		}
		for _, history := range []string{`{"role":"assistant","content":"answer","reasoning_content":"plan"}`, `{"role":"assistant","content":"answer","name":"named-agent"}`, `{"role":"assistant","tool_calls":[{"id":"c","type":"function","signature":"opaque","function":{"name":"f","arguments":"{}"}}]}`} {
			in := auditRequest(t, `{"model":"m","messages":[`+history+`]}`)
			if _, _, err := a.BuildChatRequest(context.Background(), Route{UpstreamModel: "model"}, in); err == nil {
				t.Fatalf("%s lost metadata from %s", a.Protocol(), history)
			}
		}
	}
}

func TestFixDeveloperRoleMapping(t *testing.T) {
	in := auditRequest(t, `{"model":"m","messages":[{"role":"developer","content":"instructions"},{"role":"user","content":"hi"}]}`)
	for _, a := range []Adapter{NewOpenAIAdapter(), NewAnthropicAdapter(), NewGeminiAdapter()} {
		r, _, err := a.BuildChatRequest(context.Background(), Route{UpstreamModel: "model"}, in)
		if err != nil {
			t.Fatalf("%s: %v", a.Protocol(), err)
		}
		b, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(b), "instructions") {
			t.Fatalf("%s dropped developer instruction", a.Protocol())
		}
	}
}

func TestFixUnrepresentableToolHistoryRemainsAClientError(t *testing.T) {
	in := auditRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"},{"role":"assistant","tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"c","content":"result"}]}`)
	g := testServer(t, testStore(t)).gateway
	routes := []Route{{ProviderProtocol: ProtocolGemini, UpstreamModel: "gemini-3-flash", ProviderBaseURL: "http://127.0.0.1:1", Enabled: true, Available: true, ProviderStatus: "ready", ProviderAPIKey: "mock"}}
	_, attempts, err := g.ExecuteNonStream(context.Background(), in, routes)
	var api *APIError
	if !errors.As(err, &api) || api.Status != 400 || api.Code != "unsupported_parameters" || len(attempts) != 1 {
		t.Fatalf("attempts=%+v err=%v", attempts, err)
	}
	in.Stream = true
	_, _, _, _, attempts, err = g.ExecuteStream(context.Background(), httptest.NewRecorder(), in, routes)
	if !errors.As(err, &api) || api.Status != 400 || len(attempts) != 1 {
		t.Fatalf("stream attempts=%+v err=%v", attempts, err)
	}
}

func TestFixProviderErrorEventsNeverTriggerCompatibilityRetry(t *testing.T) {
	for _, tc := range []struct{ protocol, body string }{{ProtocolOpenAI, `data: {"error":{"message":"denied"}}` + "\n\n"}, {ProtocolAnthropic, "event: error\ndata: {\"error\":{\"type\":\"overloaded_error\"}}\n\n"}, {ProtocolGemini, `data: {"error":{"code":429,"message":"quota"}}` + "\n\n"}} {
		t.Run(tc.protocol, func(t *testing.T) {
			var calls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, tc.body)
			}))
			defer up.Close()
			in := auditRequest(t, `{"model":"m","stream":true,"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,`+testPNGBase64+`"}}]}]}`)
			route := Route{ProviderProtocol: tc.protocol, ProviderBaseURL: up.URL, UpstreamModel: "model", ProviderStatus: "ready", ProviderAPIKey: "mock", Enabled: true, Available: true, Capabilities: Capabilities{InputImage: CapabilitySupported, OutputText: CapabilitySupported}}
			g := testServer(t, testStore(t)).gateway
			_, _, _, _, attempts, err := g.ExecuteStream(context.Background(), httptest.NewRecorder(), in, []Route{route})
			if err == nil || calls.Load() != 1 || len(attempts) != 1 {
				t.Fatalf("calls=%d attempts=%+v err=%v", calls.Load(), attempts, err)
			}
		})
	}
}

func TestFixCommittedGeminiTruncationHasErrorWithoutDONE(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, `data: {"candidates":[{"index":0,"content":{"parts":[{"text":"partial"}]}}]}`+"\n\n")
	}))
	defer up.Close()
	g := testServer(t, testStore(t)).gateway
	in := auditRequest(t, `{"model":"m","stream":true,"messages":[{"role":"user","content":"hello"}]}`)
	route := Route{ProviderProtocol: ProtocolGemini, ProviderBaseURL: up.URL, UpstreamModel: "model", ProviderStatus: "ready", ProviderAPIKey: "mock", Enabled: true, Available: true}
	w := httptest.NewRecorder()
	_, _, _, _, attempts, err := g.ExecuteStream(context.Background(), w, in, []Route{route})
	if err == nil || !strings.Contains(w.Body.String(), `"stream_interrupted"`) || strings.Contains(w.Body.String(), "[DONE]") || len(attempts) != 1 || attempts[0].Status != "failed" {
		t.Fatalf("body=%s attempts=%+v err=%v", w.Body.String(), attempts, err)
	}
}

func TestFixSSEChunkedLinesAndBudget(t *testing.T) {
	data := strings.Repeat("x", 150000)
	reader := NewSSEReader(strings.NewReader(": comment\r\nevent: update\r\ndata: " + data + "\r\ndata: second\r\n\r\ndata: next\n\n"))
	event, payload, err := reader.Next()
	if err != nil || event != "update" || string(payload) != data+"\nsecond" {
		t.Fatalf("event=%s bytes=%d err=%v", event, len(payload), err)
	}
	_, payload, err = reader.Next()
	if err != nil || string(payload) != "next" {
		t.Fatalf("next=%s err=%v", payload, err)
	}
	reader = NewSSEReader(strings.NewReader(strings.Repeat("data: "+strings.Repeat("x", 1024)+"\n", 2100) + "\n"))
	if _, _, err = reader.Next(); err == nil {
		t.Fatal("multi-line aggregate event escaped size limit")
	}
	reader = NewSSEReader(strings.NewReader("data: boundary\n\n"))
	reader.max = len("data: boundary\n\n")
	if _, payload, err = reader.Next(); err != nil || string(payload) != "boundary" {
		t.Fatalf("boundary=%s err=%v", payload, err)
	}
}

func TestFixIncompatibleFallbackExcludedAndConstraintPreserved(t *testing.T) {
	var nativeCalls, openAICalls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			nativeCalls.Add(1)
			http.Error(w, "must not call incompatible route", 500)
			return
		}
		openAICalls.Add(1)
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if string(body["response_format"]) != `{"type":"json_object"}` {
			t.Errorf("constraint not preserved: %s", body["response_format"])
		}
		io.WriteString(w, `{"id":"mock","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"{}"},"finish_reason":"stop"}]}`)
	}))
	defer up.Close()
	in := auditRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}],"response_format":{"type":"json_object"}}`)
	native := Route{ID: 1, ProviderProtocol: ProtocolAnthropic, ProviderBaseURL: up.URL, UpstreamModel: "model", Enabled: true, Available: true, ProviderStatus: "ready", ProviderAPIKey: "mock"}
	compatible := native
	compatible.ID = 2
	compatible.ProviderProtocol = ProtocolOpenAI
	g := testServer(t, testStore(t)).gateway
	result, attempts, err := g.ExecuteNonStream(context.Background(), in, []Route{native, compatible})
	if err != nil || result.route.ID != 2 || len(attempts) != 2 || nativeCalls.Load() != 0 || openAICalls.Load() != 1 {
		t.Fatalf("native=%d openai=%d attempts=%+v err=%v", nativeCalls.Load(), openAICalls.Load(), attempts, err)
	}
}

func TestFixMixedInstructionPrioritiesFailClosedOnTranslation(t *testing.T) {
	in := auditRequest(t, `{"model":"m","messages":[{"role":"system","content":"higher priority"},{"role":"developer","content":"lower priority"},{"role":"user","content":"hi"}]}`)
	for _, a := range []Adapter{NewAnthropicAdapter(), NewGeminiAdapter()} {
		if _, _, err := a.BuildChatRequest(context.Background(), Route{UpstreamModel: "model"}, in); err == nil {
			t.Fatalf("%s collapsed instruction precedence", a.Protocol())
		}
	}
	if _, _, err := NewOpenAIAdapter().BuildChatRequest(context.Background(), Route{UpstreamModel: "model"}, in); err != nil {
		t.Fatal(err)
	}
}

func TestFixMessagePresenceAndCaseInsensitiveAliases(t *testing.T) {
	for _, content := range []string{`null`, `""`} {
		in := auditRequest(t, `{"model":"m","messages":[{"role":"assistant","content":`+content+`,"name":"","tool_calls":[]}]}`)
		req, _, err := NewOpenAIAdapter().BuildChatRequest(context.Background(), Route{UpstreamModel: "model"}, in)
		if err != nil {
			t.Fatal(err)
		}
		var body struct {
			Messages []map[string]json.RawMessage `json:"messages"`
		}
		if err = json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if string(body.Messages[0]["content"]) != content || string(body.Messages[0]["name"]) != `""` || string(body.Messages[0]["tool_calls"]) != `[]` {
			t.Fatalf("presence changed: %#v", body.Messages[0])
		}
	}
	in := auditRequest(t, `{"model":"m","messages":[{"ROLE":"user","CONTENT":[{"type":"input_text","text":"normalized"}]}]}`)
	// Even internally populated extensions cannot reintroduce a known field alias.
	in.Messages[0].Extensions["CoNtEnT"] = json.RawMessage(`"unvalidated"`)
	req, _, err := NewOpenAIAdapter().BuildChatRequest(context.Background(), Route{UpstreamModel: "model"}, in)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(req.Body)
	if strings.Contains(string(b), `CONTENT`) || strings.Contains(string(b), `CoNtEnT`) || strings.Contains(string(b), `ROLE`) || !strings.Contains(string(b), `"content":"normalized"`) {
		t.Fatalf("alias bypassed normalization: %s", b)
	}
}

func TestFixKnownSemanticRestrictionsAreClassified(t *testing.T) {
	for _, tc := range []struct {
		adapter   Adapter
		parameter string
	}{{NewGeminiAdapter(), `"parallel_tool_calls":false`}, {NewAnthropicAdapter(), `"tools":[{"type":"function","function":{"name":"f","strict":true,"parameters":{"type":"object"}}}]`}, {NewGeminiAdapter(), `"tools":[{"type":"function","function":{"name":"f","strict":true,"parameters":{"type":"object"}}}]`}} {
		in := auditRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}],`+tc.parameter+`}`)
		_, _, err := tc.adapter.BuildChatRequest(context.Background(), Route{UpstreamModel: "model"}, in)
		var semantic *adapterSemanticError
		if !errors.As(err, &semantic) {
			t.Fatalf("%s restriction not classified: %v", tc.adapter.Protocol(), err)
		}
	}
}

package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// All endpoints in these tests are local httptest servers. In particular, the
// upstream checks the decoded body so audit capture cannot consume the body.
func reasoningFlowReply(w http.ResponseWriter, stream bool) {
	if stream {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: "+`{"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":9,"total_tokens":13,"completion_tokens_details":{"reasoning_tokens":7}}}`+"\n\ndata: [DONE]\n\n")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"id":"synthetic","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":9,"total_tokens":13,"completion_tokens_details":{"reasoning_tokens":7}}}`)
}

func reasoningFlowLog(t *testing.T, store *Store, id string) (*ReasoningRequestAudit, []AttemptLog) {
	t.Helper()
	var requestJSON sql.NullString
	var attemptsJSON string
	if err := store.DB().QueryRow(`SELECT reasoning_json,attempts_json FROM request_logs WHERE id=?`, id).Scan(&requestJSON, &attemptsJSON); err != nil {
		t.Fatal(err)
	}
	if !requestJSON.Valid {
		t.Fatal("new public request has historical NULL reasoning audit")
	}
	var audit ReasoningRequestAudit
	var attempts []AttemptLog
	if err := json.Unmarshal([]byte(requestJSON.String), &audit); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(attemptsJSON), &attempts); err != nil {
		t.Fatal(err)
	}
	return &audit, attempts
}

func reasoningFlowKey(t *testing.T, store *Store, name, mode string, allowed []string, policy KeyReasoningPolicy) string {
	t.Helper()
	token := "sk-gw-synthetic-reasoning-" + name
	if _, err := store.CreateKey(context.Background(), KeyInput{Name: name, Enabled: boolp(true), PermissionMode: mode, AllowedModels: allowed, SaveContent: false, ReasoningPolicy: &policy}, token); err != nil {
		t.Fatal(err)
	}
	return token
}

func seedReasoningFlow(t *testing.T, store *Store, base1, base2 string) {
	t.Helper()
	seedGateway(t, store, base1, base2)
	// Force policies require confirmed model metadata; ordinary follow-mode
	// gateway fixtures deliberately retain their original unknown metadata.
	if _, err := store.DB().Exec(`UPDATE routes SET reasoning_efforts_json='["low","medium","high"]'`); err != nil {
		t.Fatal(err)
	}
}

func requireReasoningFlowAttempt(t *testing.T, attempt AttemptLog, input, mapped, path, wire string) {
	t.Helper()
	audit := attempt.Reasoning
	if audit == nil || audit.InputEffort != input || audit.MappedEffort != mapped || audit.CaptureState != "captured" || audit.DispatchState != "dispatch_attempted" || audit.Parameters[path] != wire {
		t.Fatalf("attempt reasoning = %+v; want input=%q mapped=%q %s=%q", audit, input, mapped, path, wire)
	}
	encoded, err := json.Marshal(audit)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"synthetic-message-private", "synthetic-header-private", "upstream-secret", "Authorization", "messages", "contents"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("reasoning audit retained unrelated content %q: %s", secret, encoded)
		}
	}
}

func TestKeyReasoningPublicModelOverrideAndContentFreeAudit(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]json.RawMessage
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error("wire audit consumed or corrupted upstream request:", err)
			w.WriteHeader(400)
			return
		}
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()
		reasoningFlowReply(w, false)
	}))
	t.Cleanup(up.Close)
	store := testStore(t)
	seedReasoningFlow(t, store, up.URL, up.URL)
	server := testServer(t, store)
	t.Cleanup(server.CloseUpstreams)
	policy := KeyReasoningPolicy{Default: KeyReasoningRule{Mode: "follow"}, Models: map[string]KeyReasoningRule{"general-chat": {Mode: "force", Effort: "high"}}}
	token := reasoningFlowKey(t, store, "model-override", "all", nil, policy)
	for _, extra := range []string{
		``,
		`,"reasoning_effort":"low","reasoning":{"effort":"low"},"thinking":{"type":"disabled"},"generationConfig":{"thinkingConfig":{"thinkingLevel":"low"},"temperature":0.3},"generation_config":{"thinking_config":{"thinking_level":"low"}},"ReasoningForced":false,"reasoning_forced":false`,
	} {
		response := request(server.Handler(), http.MethodPost, "/v1/chat/completions", "api.example.invalid", token, []byte(`{"model":"general-chat","messages":[{"role":"user","content":"synthetic-message-private"}]`+extra+`}`))
		if response.Code != 200 {
			t.Fatalf("public request = %d: %s", response.Code, response.Body.String())
		}
		id := response.Header().Get("X-Request-ID")
		audit, attempts := reasoningFlowLog(t, store, id)
		wantReceived := ""
		if extra != "" {
			wantReceived = "low"
		}
		if audit.ReceivedEffort != wantReceived || audit.EffectiveEffort != "high" || audit.PolicyMode != "force" || audit.PolicyScope != "model" || audit.PolicyEffort != "high" {
			t.Fatalf("request reasoning = %+v", audit)
		}
		if len(attempts) != 1 {
			t.Fatalf("attempts = %+v", attempts)
		}
		requireReasoningFlowAttempt(t, attempts[0], "high", "high", "reasoning_effort", "high")
		var tokens int64
		var contentCount int
		if err := store.DB().QueryRow(`SELECT reasoning_tokens FROM request_logs WHERE id=?`, id).Scan(&tokens); err != nil || tokens != 7 {
			t.Fatalf("reasoning tokens = %d, %v", tokens, err)
		}
		if err := store.DB().QueryRow(`SELECT COUNT(*) FROM request_contents WHERE request_id=?`, id).Scan(&contentCount); err != nil || contentCount != 0 {
			t.Fatalf("save_content=false stored content: count=%d error=%v", contentCount, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("upstream calls = %d", len(bodies))
	}
	for _, body := range bodies {
		if string(body["reasoning_effort"]) != `"high"` || !strings.Contains(string(body["messages"]), "synthetic-message-private") {
			t.Fatalf("unexpected actual request body: %v", body)
		}
		for _, root := range []string{"reasoning", "thinking", "thinking_config", "thinkingConfig", "output_config"} {
			if _, exists := body[root]; exists {
				t.Fatalf("conflicting native control survived force: %s", root)
			}
		}
		for _, root := range []string{"generationConfig", "generation_config"} {
			if strings.Contains(string(body[root]), "thinking") {
				t.Fatalf("nested conflicting control survived force: %s", body[root])
			}
		}
	}
}

func TestKeyReasoningPublicFollowOverrideKeepsACLAndCannotForgeForce(t *testing.T) {
	var mu sync.Mutex
	var efforts []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Effort string `json:"reasoning_effort"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		mu.Lock()
		efforts = append(efforts, body.Effort)
		mu.Unlock()
		reasoningFlowReply(w, false)
	}))
	t.Cleanup(up.Close)
	store := testStore(t)
	seedReasoningFlow(t, store, up.URL, up.URL)
	// A client-provided internal flag would incorrectly suppress this route map.
	if _, err := store.DB().Exec(`UPDATE routes SET reasoning_effort_map_json='{"low":"medium"}'`); err != nil {
		t.Fatal(err)
	}
	server := testServer(t, store)
	t.Cleanup(server.CloseUpstreams)
	policy := KeyReasoningPolicy{Default: KeyReasoningRule{Mode: "force", Effort: "high"}, Models: map[string]KeyReasoningRule{"general-chat": {Mode: "follow"}, "route-2": {Mode: "force", Effort: "high"}}}
	token := reasoningFlowKey(t, store, "follow-override", "selected", []string{"general-chat", "route-1"}, policy)
	for _, tc := range []struct {
		model, mode, scope, effective string
		status                        int
	}{
		{"general-chat", "follow", "model", "low", 200},
		{"route-1", "force", "default", "high", 200},
		{"route-2", "", "", "", 403},
	} {
		response := request(server.Handler(), http.MethodPost, "/v1/chat/completions", "api.example.invalid", token, []byte(`{"model":"`+tc.model+`","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"low","ReasoningForced":true,"reasoning_forced":true}`))
		if response.Code != tc.status {
			t.Fatalf("%s status=%d: %s", tc.model, response.Code, response.Body.String())
		}
		if tc.status != 200 {
			if !strings.Contains(response.Body.String(), "model_not_allowed") {
				t.Fatal(response.Body.String())
			}
			continue
		}
		audit, attempts := reasoningFlowLog(t, store, response.Header().Get("X-Request-ID"))
		if audit.ReceivedEffort != "low" || audit.EffectiveEffort != tc.effective || audit.PolicyMode != tc.mode || audit.PolicyScope != tc.scope {
			t.Fatalf("%s audit=%+v", tc.model, audit)
		}
		if len(attempts) != 1 {
			t.Fatalf("attempts=%+v", attempts)
		}
		wire := tc.effective
		if tc.mode == "follow" {
			wire = "medium"
		}
		requireReasoningFlowAttempt(t, attempts[0], tc.effective, wire, "reasoning_effort", wire)
	}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(efforts, []string{"medium", "high"}) {
		t.Fatalf("policy/ACL wire efforts=%v", efforts)
	}
}

func TestKeyReasoningFallbackCapturesEachActualWireEffort(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, force := range []bool{false, true} {
			t.Run(fmt.Sprintf("stream=%t/force=%t", stream, force), func(t *testing.T) {
				var mu sync.Mutex
				var actual []string
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body struct {
						Model  string `json:"model"`
						Effort string `json:"reasoning_effort"`
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					mu.Lock()
					actual = append(actual, body.Effort)
					mu.Unlock()
					if body.Model == "first" {
						http.Error(w, "synthetic outage", 503)
						return
					}
					reasoningFlowReply(w, stream)
				}))
				t.Cleanup(up.Close)
				server := testServer(t, testStore(t))
				t.Cleanup(server.CloseUpstreams)
				req := auditRequest(t, `{"model":"group","messages":[{"role":"user","content":"synthetic-message-private"}],"reasoning_effort":"high"}`)
				req.Stream = stream
				if force {
					req, _ = applyKeyReasoningPolicy(req, KeyReasoningPolicy{Default: KeyReasoningRule{Mode: "force", Effort: "high"}})
				}
				routes := []Route{
					{ID: 1, ProviderProtocol: ProtocolOpenAI, ProviderBaseURL: up.URL, UpstreamModel: "first", Enabled: true, Available: true, ProviderStatus: "ready", ProviderAPIKey: "synthetic-header-private", ReasoningEffortMap: map[string]string{"high": "low"}},
					{ID: 2, ProviderProtocol: ProtocolOpenAI, ProviderBaseURL: up.URL, UpstreamModel: "second", Enabled: true, Available: true, ProviderStatus: "ready", ProviderAPIKey: "synthetic-header-private", ReasoningEffortMap: map[string]string{"high": "medium"}},
				}
				var attempts []AttemptLog
				var err error
				if stream {
					_, _, _, _, attempts, err = server.gateway.ExecuteStream(context.Background(), httptest.NewRecorder(), req, routes)
				} else {
					_, attempts, err = server.gateway.ExecuteNonStream(context.Background(), req, routes)
				}
				if err != nil || len(attempts) != 2 {
					t.Fatalf("attempts=%+v error=%v", attempts, err)
				}
				// A forced effort goes through the same route map as a followed one.
				want := []string{"low", "medium"}
				for i, attempt := range attempts {
					requireReasoningFlowAttempt(t, attempt, "high", want[i], "reasoning_effort", want[i])
					if attempt.Reasoning.UpstreamModel != routes[i].UpstreamModel {
						t.Fatalf("wrong upstream model: %+v", attempt.Reasoning)
					}
				}
				if attempts[0].Status != "failed" || attempts[1].Status != "success" {
					t.Fatalf("fallback status=%+v", attempts)
				}
				mu.Lock()
				defer mu.Unlock()
				if !reflect.DeepEqual(actual, want) {
					t.Fatalf("actual upstream efforts=%v want=%v", actual, want)
				}
				if req.ReasoningEffort != "high" || string(req.Raw["reasoning_effort"]) != `"high"` {
					t.Fatal("fallback mutated original effort")
				}
			})
		}
	}
}

func TestKeyReasoningForcedUnsupportedUsesAuditedDefault(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint(stream), func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				controls, err := readReasoningParameters(r.Body)
				if err != nil || len(controls) != 0 {
					t.Errorf("default fallback sent controls=%v error=%v", controls, err)
				}
				if strings.Contains(r.URL.Path, "generateContent") {
					_, _ = io.WriteString(w, `{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`)
					return
				}
				reasoningFlowReply(w, stream)
			}))
			t.Cleanup(up.Close)
			store := testStore(t)
			seedReasoningFlow(t, store, up.URL, up.URL)
			// Both routes can chat but are explicitly incapable of high reasoning.
			if _, err := store.DB().Exec(`UPDATE routes SET cap_reasoning_override='unsupported'`); err != nil {
				t.Fatal(err)
			}
			server := testServer(t, store)
			t.Cleanup(server.CloseUpstreams)
			token := reasoningFlowKey(t, store, "unsupported", "all", nil, KeyReasoningPolicy{Default: KeyReasoningRule{Mode: "force", Effort: "high"}})
			response := request(server.Handler(), http.MethodPost, "/v1/chat/completions", "api.example.invalid", token, []byte(fmt.Sprintf(`{"model":"general-chat","stream":%t,"messages":[{"role":"user","content":"hi"}]}`, stream)))
			if response.Code != 200 {
				t.Fatalf("forced unsupported status=%d body=%s", response.Code, response.Body.String())
			}
			audit, attempts := reasoningFlowLog(t, store, response.Header().Get("X-Request-ID"))
			if audit.EffectiveEffort != "high" || len(attempts) != 1 || attempts[0].Reasoning.Fallback == nil || attempts[0].Reasoning.Fallback.ReasonCode != "model_reasoning_unsupported" || attempts[0].Reasoning.MappedEffort != "" {
				t.Fatalf("audit=%+v attempts=%+v", audit, attempts)
			}
			var final string
			if err := store.DB().QueryRow(`SELECT final_error FROM request_logs WHERE id=?`, response.Header().Get("X-Request-ID")).Scan(&final); err != nil || final != "" {
				t.Fatalf("logged error=%q err=%v", final, err)
			}
			// Adapter inability is a separate, explicit preflight fallback reason.
			req, _ := applyKeyReasoningPolicy(auditRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}]}`), KeyReasoningPolicy{Default: KeyReasoningRule{Mode: "force", Effort: "high"}})
			req.Stream = false
			route := Route{ID: 9, ProviderProtocol: ProtocolGemini, ProviderBaseURL: up.URL, UpstreamModel: "gemini-2.5-flash", Enabled: true, Available: true, ProviderStatus: "ready", ProviderAPIKey: "mock"}
			var execErr error
			_, attempts, execErr = server.gateway.ExecuteNonStream(context.Background(), req, []Route{route})
			if execErr != nil || len(attempts) != 1 || attempts[0].Reasoning.DispatchState != "dispatch_attempted" || attempts[0].Reasoning.Fallback == nil || attempts[0].Reasoning.Fallback.ReasonCode != "adapter_effort_unsupported" {
				t.Fatalf("unrepresentable force attempts=%+v error=%v", attempts, execErr)
			}
		})
	}
}

func TestKeyReasoningNativeWireParametersAreCaptured(t *testing.T) {
	for _, tc := range []struct {
		protocol, model, path string
		params                map[string]any
		response              string
	}{
		{ProtocolGemini, "gemini-3-flash", "generationConfig.thinkingConfig.thinkingLevel", map[string]any{"generationConfig.thinkingConfig.thinkingLevel": "high"}, `{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":2,"thoughtsTokenCount":7}}`},
		{ProtocolAnthropic, "claude-sonnet-4-6", "output_config.effort", map[string]any{"thinking.type": "adaptive", "output_config.effort": "high"}, `{"id":"synthetic","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":4,"output_tokens":9}}`},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			var wire map[string]any
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
					t.Error(err)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.response)
			}))
			t.Cleanup(up.Close)
			server := testServer(t, testStore(t))
			t.Cleanup(server.CloseUpstreams)
			req, _ := applyKeyReasoningPolicy(auditRequest(t, `{"model":"m","messages":[{"role":"user","content":"synthetic-message-private"}],"reasoning_effort":"low"}`), KeyReasoningPolicy{Default: KeyReasoningRule{Mode: "force", Effort: "high"}})
			route := Route{ProviderProtocol: tc.protocol, ProviderBaseURL: up.URL, UpstreamModel: tc.model, Enabled: true, Available: true, ProviderStatus: "ready", ProviderAPIKey: "synthetic-header-private"}
			_, attempts, err := server.gateway.ExecuteNonStream(context.Background(), req, []Route{route})
			if err != nil || len(attempts) != 1 {
				t.Fatalf("native attempts=%+v err=%v", attempts, err)
			}
			requireReasoningFlowAttempt(t, attempts[0], "high", "high", tc.path, "high")
			if !reflect.DeepEqual(attempts[0].Reasoning.Parameters, tc.params) {
				t.Fatalf("native controls=%#v want=%#v", attempts[0].Reasoning.Parameters, tc.params)
			}
			if len(wire) == 0 {
				t.Fatal("audit consumed native request body")
			}
		})
	}
}

// Simulate a regression in a protocol adapter: request metadata remains high,
// while the serialized wire field is omitted/lowered or cannot be audited.
// The executor must verify what BuildChatRequest actually returned.
type reasoningFlowBrokenAdapter struct {
	*OpenAIAdapter
	mode string
}

func (adapter reasoningFlowBrokenAdapter) BuildChatRequest(ctx context.Context, route Route, input ChatRequest) (*http.Request, []string, error) {
	if input.ReasoningEffort == "" {
		return adapter.OpenAIAdapter.BuildChatRequest(ctx, route, input)
	}
	input.Raw = cloneRawMap(input.Raw)
	delete(input.Raw, "reasoning_effort")
	input.ReasoningEffort = ""
	if adapter.mode == "lowered" {
		input.ReasoningEffort = "low"
	}
	req, changes, err := adapter.OpenAIAdapter.BuildChatRequest(ctx, route, input)
	if req != nil && adapter.mode == "unavailable" {
		req.GetBody = nil
	}
	return req, changes, err
}

func TestKeyReasoningForcedChecksActualSerializedBodyBeforeDispatch(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, mode := range []string{"omitted", "lowered", "unavailable"} {
			t.Run(fmt.Sprintf("stream=%t/%s", stream, mode), func(t *testing.T) {
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					controls, readErr := readReasoningParameters(r.Body)
					if readErr != nil || len(controls) != 0 {
						t.Errorf("fallback did not omit controls: %v %v", controls, readErr)
					}
					reasoningFlowReply(w, stream)
				}))
				t.Cleanup(up.Close)
				server := testServer(t, testStore(t))
				t.Cleanup(server.CloseUpstreams)
				server.gateway.adapters = NewAdapterRegistry(reasoningFlowBrokenAdapter{OpenAIAdapter: &OpenAIAdapter{}, mode: mode})
				req, _ := applyKeyReasoningPolicy(auditRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}]}`), KeyReasoningPolicy{Default: KeyReasoningRule{Mode: "force", Effort: "high"}})
				req.Stream = stream
				route := Route{ProviderProtocol: ProtocolOpenAI, ProviderBaseURL: up.URL, UpstreamModel: "upstream", Enabled: true, Available: true, ProviderStatus: "ready", ProviderAPIKey: "mock"}
				var attempts []AttemptLog
				var err error
				if stream {
					_, _, _, _, attempts, err = server.gateway.ExecuteStream(context.Background(), httptest.NewRecorder(), req, []Route{route})
				} else {
					_, attempts, err = server.gateway.ExecuteNonStream(context.Background(), req, []Route{route})
				}
				if err != nil || len(attempts) != 2 || attempts[1].Status != "success" || attempts[1].Reasoning.Fallback == nil || attempts[1].Reasoning.Fallback.ReasonCode != "adapter_wire_mismatch" {
					t.Fatalf("wire mismatch attempts=%+v error=%v", attempts, err)
				}
				audit := attempts[0].Reasoning
				if audit == nil || audit.InputEffort != "high" || audit.MappedEffort != "high" || audit.DispatchState == "dispatch_attempted" {
					t.Fatalf("wire mismatch audit=%+v", audit)
				}
				if mode == "unavailable" {
					if audit.CaptureState != "unavailable" {
						t.Fatalf("unreadable capture=%+v", audit)
					}
				} else if audit.CaptureState != "captured" || (mode == "lowered" && audit.Parameters["reasoning_effort"] != "low") || (mode == "omitted" && len(audit.Parameters) != 0) {
					t.Fatalf("actual mismatch not captured: %+v", audit)
				}
			})
		}
	}
}

func TestKeyReasoningPlaygroundFollowAuditPersistsWithoutContent(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Stream bool   `json:"stream"`
			Effort string `json:"reasoning_effort"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body.Effort != "low" {
			t.Errorf("Playground wire effort=%q", body.Effort)
		}
		reasoningFlowReply(w, body.Stream)
	}))
	t.Cleanup(up.Close)
	store := testStore(t)
	server := testServer(t, store)
	t.Cleanup(server.CloseUpstreams)
	for _, stream := range []bool{false, true} {
		body, err := json.Marshal(playgroundInput{TargetType: "temporary", BaseURL: up.URL, APIKey: "synthetic-header-private", Protocol: ProtocolOpenAI, Request: json.RawMessage(fmt.Sprintf(`{"model":"upstream","stream":%t,"messages":[{"role":"user","content":"synthetic-message-private"}],"reasoning_effort":"low"}`, stream))})
		if err != nil {
			t.Fatal(err)
		}
		response := httptest.NewRecorder()
		server.adminPlayground(response, httptest.NewRequest(http.MethodPost, "/admin/api/tools/playground", strings.NewReader(string(body))))
		var result struct {
			RequestID string `json:"request_id"`
			Success   bool   `json:"success"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || response.Code != 200 || !result.Success {
			t.Fatalf("Playground status=%d body=%s err=%v", response.Code, response.Body.String(), err)
		}
		audit, attempts := reasoningFlowLog(t, store, result.RequestID)
		if audit.PolicyMode != "follow" || audit.PolicyScope != "default" || audit.ReceivedEffort != "low" || audit.EffectiveEffort != "low" || audit.ReceivedParameters["reasoning_effort"] != "low" {
			t.Fatalf("Playground request audit=%+v", audit)
		}
		if len(attempts) != 1 {
			t.Fatalf("Playground attempts=%+v", attempts)
		}
		requireReasoningFlowAttempt(t, attempts[0], "low", "low", "reasoning_effort", "low")
		var count int
		if err := store.DB().QueryRow(`SELECT COUNT(*) FROM request_contents WHERE request_id=?`, result.RequestID).Scan(&count); err != nil || count != 0 {
			t.Fatalf("Playground persisted content: %d %v", count, err)
		}
	}
}

func TestKeyReasoningCaptureEmptyUnavailableAndRedaction(t *testing.T) {
	// Empty captured controls are meaningful current evidence, distinct from
	// missing historical attempt metadata and an unreadable request body.
	request, err := http.NewRequest(http.MethodPost, "http://synthetic.invalid", strings.NewReader(`{"messages":[{"content":"synthetic-message-private"}],"metadata":{"reasoning_effort":"high"}}`))
	if err != nil {
		t.Fatal(err)
	}
	audit := beginReasoningAttempt(ChatRequest{}, Route{ProviderProtocol: ProtocolOpenAI})
	captureReasoningAttempt(audit, request)
	if audit.CaptureState != "captured" || audit.Parameters == nil || len(audit.Parameters) != 0 {
		t.Fatalf("captured empty=%+v", audit)
	}
	body, _ := io.ReadAll(request.Body)
	if !strings.Contains(string(body), "synthetic-message-private") {
		t.Fatal("capture consumed original body")
	}
	encoded, _ := json.Marshal(AttemptLog{Reasoning: audit})
	if !strings.Contains(string(encoded), `"parameters":{}`) {
		t.Fatalf("empty capture became unknown: %s", encoded)
	}
	historical, _ := json.Marshal(AttemptLog{})
	if strings.Contains(string(historical), `"reasoning"`) {
		t.Fatalf("historical attempt acquired audit: %s", historical)
	}
	unavailable := beginReasoningAttempt(ChatRequest{}, Route{})
	request.GetBody = nil
	captureReasoningAttempt(unavailable, request)
	if unavailable.CaptureState != "unavailable" || unavailable.DispatchState != "not_sent" {
		t.Fatalf("unavailable capture=%+v", unavailable)
	}
	controls, err := readReasoningParameters(strings.NewReader(`{"reasoning":{"effort":"api_key=synthetic-secret"},"thinking":{"type":"<script>private</script>","budget_tokens":2048},"generationConfig":{"thinkingConfig":{"thinkingLevel":"high","includeThoughts":true}},"messages":[{"content":"synthetic-message-private"}],"Authorization":"synthetic-header-private"}`))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"reasoning.effort": "[unrecognized]", "thinking.type": "[unrecognized]", "thinking.budget_tokens": int64(2048), "generationConfig.thinkingConfig.thinkingLevel": "high", "generationConfig.thinkingConfig.includeThoughts": true}
	if !reflect.DeepEqual(controls, want) {
		t.Fatalf("safe controls=%#v want=%#v", controls, want)
	}
	encoded, _ = json.Marshal(controls)
	if strings.Contains(string(encoded), "synthetic-") || strings.Contains(string(encoded), "script") {
		t.Fatalf("unsafe controls entered audit: %s", encoded)
	}
}

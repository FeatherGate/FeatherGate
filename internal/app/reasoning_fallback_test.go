package app

import (
	"context"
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

func fallbackTestRoute(base string) Route {
	return Route{ID: 1, ProviderProtocol: ProtocolOpenAI, ProviderBaseURL: base, UpstreamModel: "upstream", Enabled: true, Available: true, ProviderStatus: "ready", ProviderAPIKey: "synthetic-private-upstream-key"}
}

func executeFallbackTest(g *Gateway, req ChatRequest, route Route) ([]AttemptLog, *httptest.ResponseRecorder, error) {
	recorder := httptest.NewRecorder()
	if req.Stream {
		_, _, _, _, attempts, err := g.ExecuteStream(context.Background(), recorder, req, []Route{route})
		return attempts, recorder, err
	}
	result, attempts, err := g.ExecuteNonStream(context.Background(), req, []Route{route})
	if err == nil {
		_, _ = recorder.Write(result.payload)
	}
	return attempts, recorder, err
}

func TestReasoningFallbackHTTPOnlyForControlRejection(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, force := range []bool{false, true} {
			for _, tc := range []struct {
				name         string
				status       int
				body         string
				retry        bool
				alwaysReject bool
			}{
				{"unsupported effort", 400, `{"error":{"code":"unsupported_value","message":"reasoning_effort high is not supported"}}`, true, false},
				{"invalid thinking", 422, `{"error":{"message":"thinkingConfig.thinkingLevel has invalid value"}}`, true, false},
				{"field in param", 400, `{"error":{"param":"reasoning_effort","message":"Unsupported value"}}`, true, false},
				{"bounded retry", 400, `{"error":{"message":"reasoning_effort is unsupported"}}`, true, true},
				{"unrelated validation", 400, `{"error":{"message":"messages must not be empty"}}`, false, false},
				{"mere mention", 400, `{"error":{"message":"reasoning_effort high was requested; messages is invalid"}}`, false, false},
				{"separate sentence", 400, `{"error":{"message":"reasoning_effort high was requested. temperature is invalid"}}`, false, false},
				{"unrelated same clause", 400, `{"error":{"message":"invalid temperature for requested reasoning_effort high"}}`, false, false},
				{"authentication", 401, `{"error":{"message":"reasoning_effort is unsupported"}}`, false, false},
				{"rate limit", 429, `{"error":{"message":"reasoning_effort is unsupported"}}`, false, false},
				{"quota within 400", 400, `{"error":{"code":"insufficient_quota","message":"reasoning_effort is unsupported because quota is exhausted"}}`, false, false},
				{"transient status", 503, `{"error":{"message":"reasoning_effort is unsupported"}}`, false, false},
			} {
				t.Run(fmt.Sprintf("stream=%t/force=%t/%s", stream, force, tc.name), func(t *testing.T) {
					var mu sync.Mutex
					var bodies []map[string]json.RawMessage
					up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						var body map[string]json.RawMessage
						if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
							t.Error(err)
						}
						mu.Lock()
						bodies = append(bodies, body)
						call := len(bodies)
						mu.Unlock()
						if call == 1 || tc.alwaysReject {
							w.Header().Set("Content-Type", "application/json")
							w.WriteHeader(tc.status)
							_, _ = io.WriteString(w, tc.body)
							return
						}
						reasoningFlowReply(w, stream)
					}))
					t.Cleanup(up.Close)
					server := testServer(t, testStore(t))
					t.Cleanup(server.CloseUpstreams)
					req := auditRequest(t, `{"model":"m","messages":[{"role":"assistant","reasoning_content":"private history","thought_signature":"signed-private-value","tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"c","content":"result"},{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object"}}}],"reasoning_effort":"high"}`)
					req.Stream = stream
					if force {
						req, _ = applyKeyReasoningPolicy(req, KeyReasoningPolicy{Default: KeyReasoningRule{Mode: "force", Effort: "high"}})
					}
					attempts, _, err := executeFallbackTest(server.gateway, req, fallbackTestRoute(up.URL))
					wantCalls := 1
					if tc.retry {
						wantCalls = 2
					}
					mu.Lock()
					defer mu.Unlock()
					if len(bodies) != wantCalls || len(attempts) != wantCalls {
						t.Fatalf("calls=%d attempts=%+v error=%v", len(bodies), attempts, err)
					}
					wantSuccess := tc.retry && !tc.alwaysReject
					if (err == nil) != wantSuccess {
						t.Fatalf("success=%t error=%v", wantSuccess, err)
					}
					if !tc.retry {
						return
					}
					fallback := attempts[1].Reasoning
					if fallback.Fallback == nil || fallback.Fallback.RequestedEffort != "high" || fallback.Fallback.EffectiveEffort != "" || fallback.Fallback.ReasonCode != "upstream_reasoning_rejected" || fallback.Fallback.TriggerHTTPStatus != tc.status || fallback.InputEffort != "high" || fallback.MappedEffort != "" || len(fallback.Parameters) != 0 {
						t.Fatalf("fallback evidence=%+v", fallback)
					}
					if _, exists := bodies[1]["reasoning_effort"]; exists {
						t.Fatal("fallback retained effort")
					}
					for _, field := range []string{"messages", "tools"} {
						if !reflect.DeepEqual(bodies[0][field], bodies[1][field]) {
							t.Fatalf("reasoning-only retry changed %s", field)
						}
					}
					encoded, _ := json.Marshal(fallback)
					if strings.Contains(string(encoded), "private") {
						t.Fatalf("fallback audit leaked content: %s", encoded)
					}
				})
			}
		}
	}
}

func TestReasoningFallbackFirstSSEErrorAndNoRetryAfterOutput(t *testing.T) {
	for _, tc := range []struct {
		name      string
		prefix    string
		errorJSON string
		retry     bool
	}{
		{"reasoning before output", "", `{"error":{"code":400,"message":"reasoning_effort is unsupported"}}`, true},
		{"reasoning after content", "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"}}]}\n\n", `{"error":{"code":400,"message":"reasoning_effort is unsupported"}}`, false},
		{"unrelated before output", "", `{"error":{"code":400,"message":"invalid messages"}}`, false},
		{"authentication before output", "", `{"error":{"code":401,"message":"reasoning_effort is unsupported"}}`, false},
		{"quota before output", "", `{"error":{"code":429,"message":"reasoning_effort is unsupported"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			calls := 0
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				calls++
				call := calls
				mu.Unlock()
				if call == 1 {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, tc.prefix+"data: "+tc.errorJSON+"\n\n")
					return
				}
				reasoningFlowReply(w, true)
			}))
			t.Cleanup(up.Close)
			server := testServer(t, testStore(t))
			t.Cleanup(server.CloseUpstreams)
			req, _ := applyKeyReasoningPolicy(auditRequest(t, `{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`), KeyReasoningPolicy{Default: KeyReasoningRule{Mode: "force", Effort: "high"}})
			attempts, recorder, err := executeFallbackTest(server.gateway, req, fallbackTestRoute(up.URL))
			mu.Lock()
			defer mu.Unlock()
			want := 1
			if tc.retry {
				want = 2
			}
			if calls != want || len(attempts) != want || (err == nil) != tc.retry {
				t.Fatalf("calls=%d attempts=%+v error=%v", calls, attempts, err)
			}
			if tc.retry && (attempts[1].Reasoning.Fallback == nil || attempts[1].Reasoning.Fallback.ReasonCode != "upstream_reasoning_rejected") {
				t.Fatalf("missing SSE fallback evidence: %+v", attempts)
			}
			if tc.prefix != "" && (!strings.Contains(recorder.Body.String(), "partial") || strings.Contains(recorder.Body.String(), "[DONE]")) {
				t.Fatalf("partial stream delivery=%s", recorder.Body.String())
			}
		})
	}
}

func TestReasoningFallbackUnknownClientEffortIsRedactedForBothModes(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint(stream), func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				controls, err := readReasoningParameters(r.Body)
				if err != nil || len(controls) != 0 {
					t.Errorf("unknown effort dispatched controls=%v error=%v", controls, err)
				}
				reasoningFlowReply(w, stream)
			}))
			t.Cleanup(up.Close)
			server := testServer(t, testStore(t))
			t.Cleanup(server.CloseUpstreams)
			req, err := ValidateChatRequest([]byte(fmt.Sprintf(`{"model":"m","stream":%t,"messages":[{"role":"user","content":"hi"}],"reasoning_effort":"private-unrecognized-control"}`, stream)))
			if err != nil {
				t.Fatal(err)
			}
			attempts, _, err := executeFallbackTest(server.gateway, req, fallbackTestRoute(up.URL))
			if err != nil || len(attempts) != 1 || attempts[0].Reasoning.Fallback == nil {
				t.Fatalf("attempts=%+v error=%v", attempts, err)
			}
			audit := attempts[0].Reasoning
			if audit.InputEffort != "[unrecognized]" || audit.Fallback.RequestedEffort != "[unrecognized]" || audit.Fallback.ReasonCode != "invalid_client_effort" || audit.MappedEffort != "" {
				t.Fatalf("unknown fallback evidence=%+v", audit)
			}
			encoded, _ := json.Marshal(attempts)
			if strings.Contains(string(encoded), "private-unrecognized") {
				t.Fatal("unbounded effort leaked into logs")
			}
		})
	}
}

func TestReasoningFallbackRemovesCompetingControlsOnly(t *testing.T) {
	req := auditRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"high","reasoning":{"effort":"high","budget_tokens":1000},"thinking":{"type":"enabled","budget_tokens":1000},"thinking_budget":1000,"thinkingConfig":{"thinkingLevel":"high"},"thinking_config":{"thinking_level":"high"},"generationConfig":{"thinkingConfig":{"thinkingLevel":"high"},"temperature":0.3},"generation_config":{"thinking_config":{"thinking_level":"high"},"temperature":0.4},"output_config":{"effort":"high","format":"json"},"temperature":0.2}`)
	req.ReasoningForced = true
	adapted := withoutReasoningEffort(req)
	if adapted.ReasoningForced || adapted.ReasoningEffort != "" || !reflect.DeepEqual(adapted.Messages, req.Messages) || !reflect.DeepEqual(adapted.Tools, req.Tools) {
		t.Fatal("fallback changed history or retained forced effort")
	}
	if parameters := reasoningParametersFromRaw(adapted.Raw); len(parameters) != 0 {
		t.Fatalf("competing controls remain: %v", parameters)
	}
	for _, field := range []string{"generationConfig", "generation_config", "output_config", "temperature"} {
		if len(adapted.Raw[field]) == 0 {
			t.Fatalf("fallback removed unrelated %s", field)
		}
	}
	if req.ReasoningEffort != "high" || len(req.Raw["thinking"]) == 0 {
		t.Fatal("fallback mutated original request")
	}
}

func TestReasoningNoneFallbackIncludesMetadataNativeAndHTTPRejection(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, force := range []bool{false, true} {
			for _, scenario := range []string{"capability", "allowed efforts", "native conversion", "HTTP rejection"} {
				t.Run(fmt.Sprintf("stream=%t/force=%t/%s", stream, force, scenario), func(t *testing.T) {
					var mu sync.Mutex
					calls := 0
					up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						controls, err := readReasoningParameters(r.Body)
						if err != nil {
							t.Error(err)
						}
						mu.Lock()
						calls++
						call := calls
						mu.Unlock()
						if scenario == "HTTP rejection" && call == 1 {
							if controls["reasoning_effort"] != "none" {
								t.Errorf("preferred none not sent: %v", controls)
							}
							w.Header().Set("Content-Type", "application/json")
							w.WriteHeader(400)
							_, _ = io.WriteString(w, `{"error":{"message":"reasoning_effort none is not supported"}}`)
							return
						}
						if len(controls) != 0 {
							t.Errorf("default controls=%v", controls)
						}
						if scenario == "native conversion" {
							payload := `{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`
							if stream {
								w.Header().Set("Content-Type", "text/event-stream")
								_, _ = io.WriteString(w, "data: "+payload+"\n\n")
							} else {
								_, _ = io.WriteString(w, payload)
							}
							return
						}
						reasoningFlowReply(w, stream)
					}))
					t.Cleanup(up.Close)
					server := testServer(t, testStore(t))
					t.Cleanup(server.CloseUpstreams)
					req := auditRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"none"}`)
					req.Stream = stream
					if force {
						req, _ = applyKeyReasoningPolicy(req, KeyReasoningPolicy{Default: KeyReasoningRule{Mode: "force", Effort: "none"}})
					}
					route := fallbackTestRoute(up.URL)
					wantCode, wantCalls := "model_reasoning_unsupported", 1
					switch scenario {
					case "capability":
						route.Capabilities.Reasoning = CapabilityUnsupported
					case "allowed efforts":
						// An explicitly empty list has no level to fall back to.
						route.SupportedReasoningEfforts = &[]string{}
						wantCode = "model_effort_unsupported"
					case "native conversion":
						route.ProviderProtocol, route.UpstreamModel = ProtocolGemini, "gemini-3-pro"
						wantCode = "adapter_effort_unsupported"
					case "HTTP rejection":
						wantCode, wantCalls = "upstream_reasoning_rejected", 2
					}
					attempts, _, err := executeFallbackTest(server.gateway, req, route)
					mu.Lock()
					defer mu.Unlock()
					if err != nil || calls != wantCalls || len(attempts) != wantCalls {
						t.Fatalf("calls=%d attempts=%+v error=%v", calls, attempts, err)
					}
					last := attempts[len(attempts)-1].Reasoning
					if last.InputEffort != "none" || last.MappedEffort != "" || last.Fallback == nil || last.Fallback.RequestedEffort != "none" || last.Fallback.ReasonCode != wantCode {
						t.Fatalf("none fallback audit=%+v", last)
					}
				})
			}
		}
	}
}

func TestReasoningNativeOnlyControlsHaveExplicitFallbackAudit(t *testing.T) {
	for _, protocol := range []string{ProtocolAnthropic, ProtocolGemini} {
		t.Run(protocol, func(t *testing.T) {
			req := auditRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}],"thinking":{"type":"enabled","budget_tokens":1024},"enable_thinking":true}`)
			route := fallbackTestRoute("http://127.0.0.1:1234")
			route.ProviderProtocol, route.UpstreamModel = protocol, "gemini-3-flash"
			plans := initialRouteAttempts([]Route{route}, req)
			if len(plans) != 1 || plans[0].fallback == nil || plans[0].fallback.ReasonCode != "adapter_native_controls_unsupported" || plans[0].fallback.RequestedEffort != "[native controls]" {
				t.Fatalf("native controls silently adapted: %+v", plans)
			}
			plan := plans[0]
			if len(reasoningParametersFromRaw(plan.request.Raw)) != 0 || !reflect.DeepEqual(plan.request.Messages, req.Messages) {
				t.Fatal("native controls fallback changed history or kept controls")
			}
			adapter, _ := NewAdapterRegistry(NewGeminiAdapter(), NewAnthropicAdapter()).Get(protocol)
			built, _, err := adapter.BuildChatRequest(context.Background(), route, plan.request)
			if err != nil {
				t.Fatal(err)
			}
			defer built.Body.Close()
			controls, err := readReasoningParameters(built.Body)
			if err != nil || len(controls) != 0 {
				t.Fatalf("native default body controls=%v error=%v", controls, err)
			}
		})
	}
}

func TestReasoningFallbackNeverStripsSignedAssistantMetadataWithoutTools(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, protocol := range []string{ProtocolAnthropic, ProtocolGemini} {
			t.Run(fmt.Sprintf("stream=%t/%s", stream, protocol), func(t *testing.T) {
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					t.Error("native fallback discarded signed assistant metadata and dispatched")
					w.WriteHeader(500)
				}))
				t.Cleanup(up.Close)
				server := testServer(t, testStore(t))
				t.Cleanup(server.CloseUpstreams)
				req := auditRequest(t, `{"model":"m","messages":[{"role":"assistant","content":"earlier answer","reasoning_content":"private reasoning history","thought_signature":"private signature"},{"role":"user","content":"continue"}],"reasoning_effort":"high"}`)
				req.Stream = stream
				if hasToolHistory(req) {
					t.Fatal("fixture must exercise signed history without tool calls")
				}
				route := fallbackTestRoute(up.URL)
				route.ProviderProtocol, route.UpstreamModel = protocol, "gemini-3-flash"
				route.Capabilities.Reasoning = CapabilityUnsupported
				plans := initialRouteAttempts([]Route{route}, req)
				if len(plans) != 1 || !reflect.DeepEqual(plans[0].request.Messages, req.Messages) {
					t.Fatal("reasoning preflight changed signed assistant history")
				}
				attempts, _, err := executeFallbackTest(server.gateway, req, route)
				if err == nil || len(attempts) != 1 || attempts[0].Reasoning.Fallback == nil || attempts[0].Reasoning.DispatchState == "dispatch_attempted" {
					t.Fatalf("native signed-history validation bypassed: attempts=%+v error=%v", attempts, err)
				}
				for _, change := range attempts[0].ParameterChanges {
					if strings.Contains(change, "messages[") {
						t.Fatalf("fallback changed history: %s", change)
					}
				}
			})
		}
	}
}

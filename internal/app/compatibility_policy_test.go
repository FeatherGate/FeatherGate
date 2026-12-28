package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestCompatibilityPolicyPrefersFaithfulThenRecordsDegradation(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, faithfulAvailable := range []bool{false, true} {
			t.Run(stringJSON([]bool{stream, faithfulAvailable}), func(t *testing.T) {
				var calls []string
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body map[string]json.RawMessage
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					if r.URL.Path == "/chat/completions" {
						calls = append(calls, "openai")
						if string(body["response_format"]) != `{"type":"json_object"}` {
							t.Error("faithful route lost constraint")
						}
						if !faithfulAvailable {
							http.Error(w, "synthetic outage", 503)
							return
						}
						if stream {
							w.Header().Set("Content-Type", "text/event-stream")
							io.WriteString(w, "data: "+`{"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
						} else {
							io.WriteString(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
						}
						return
					}
					calls = append(calls, "gemini")
					if _, exists := body["response_format"]; exists {
						t.Error("unsupported field reached native provider")
					}
					payload := `{"candidates":[{"index":0,"content":{"parts":[{"text":"best effort"}]},"finishReason":"STOP"}]}`
					if stream {
						w.Header().Set("Content-Type", "text/event-stream")
						payload = "data: " + payload + "\n\n"
					}
					io.WriteString(w, payload)
				}))
				defer up.Close()
				request := auditRequest(t, `{"model":"m","messages":[{"role":"user","content":"hello"}],"response_format":{"type":"json_object"}}`)
				request.Stream = stream
				native := Route{ID: 1, ProviderProtocol: ProtocolGemini, ProviderBaseURL: up.URL, UpstreamModel: "gemini-2.5-flash", Enabled: true, Available: true, ProviderStatus: "ready", ProviderAPIKey: "mock"}
				faithful := native
				faithful.ID = 2
				faithful.ProviderProtocol = ProtocolOpenAI
				g := testServer(t, testStore(t)).gateway
				var attempts []AttemptLog
				var err error
				if stream {
					w := httptest.NewRecorder()
					_, _, _, _, attempts, err = g.ExecuteStream(context.Background(), w, request, []Route{native, faithful})
					if err == nil && !strings.Contains(w.Body.String(), "[DONE]") {
						t.Error("successful stream did not finish")
					}
				} else {
					_, attempts, err = g.ExecuteNonStream(context.Background(), request, []Route{native, faithful})
				}
				if err != nil {
					t.Fatal(err)
				}
				wantCalls := []string{"openai"}
				if !faithfulAvailable {
					wantCalls = append(wantCalls, "gemini")
				}
				if !reflect.DeepEqual(calls, wantCalls) {
					t.Fatalf("calls=%v want=%v", calls, wantCalls)
				}
				last := attempts[len(attempts)-1]
				if !faithfulAvailable && !containsString(last.ParameterChanges, "response_format:dropped_unsupported_for_gemini") {
					t.Fatalf("missing degradation audit: %+v", last)
				}
				if string(request.Raw["response_format"]) != `{"type":"json_object"}` {
					t.Fatal("fallback mutated original request")
				}
			})
		}
	}
}

func TestCompatibilityNativeOnlyReturnsBestEffort(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"id":"synthetic","type":"message","role":"assistant","content":[{"type":"text","text":"answer"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	defer up.Close()
	request := auditRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}],"response_format":{"type":"json_schema","json_schema":{"name":"x","schema":{"type":"object"}}}}`)
	route := Route{ProviderProtocol: ProtocolAnthropic, ProviderBaseURL: up.URL, UpstreamModel: "model", Enabled: true, Available: true, ProviderStatus: "ready", ProviderAPIKey: "mock"}
	g := testServer(t, testStore(t)).gateway
	result, attempts, err := g.ExecuteNonStream(context.Background(), request, []Route{route})
	if err != nil || result.text != "answer" || len(attempts) != 2 {
		t.Fatalf("result=%s attempts=%+v err=%v", result.text, attempts, err)
	}
	if !containsString(attempts[1].ParameterChanges, "response_format:dropped_unsupported_for_anthropic") {
		t.Fatalf("no audit: %+v", attempts)
	}
}

func TestCompatibilityAdaptationPreservesOriginalHistory(t *testing.T) {
	request := auditRequest(t, `{"model":"m","metadata":{"session_id":"synthetic-session"},"messages":[{"role":"system","content":"system"},{"role":"developer","content":"developer"},{"role":"user","content":"hi"},{"role":"assistant","content":null,"reasoning_content":"synthetic reasoning","tool_calls":[{"id":"call-1","type":"function","extra_content":{"google":{"thought_signature":"synthetic-signature"}},"function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call-1","content":"result"}],"parallel_tool_calls":false,"response_format":{"type":"json_object"},"tools":[{"type":"function","function":{"name":"f","strict":true,"parameters":{"type":"object"}}}]}`)
	before, _ := json.Marshal(request)
	adapted, changes := degradeAdapterRequest(request, Route{ProviderProtocol: ProtocolGemini, UpstreamModel: "gemini-2.5-flash"})
	after, _ := json.Marshal(request)
	if string(before) != string(after) {
		t.Fatal("adaptation mutated shared request")
	}
	if validateAdapterSemantics(adapted, ProtocolGemini) != nil {
		t.Fatal("optional metadata was not adapted")
	}
	if len(changes) < 5 || strings.Contains(strings.Join(changes, " "), "synthetic-signature") || strings.Contains(strings.Join(changes, " "), "synthetic reasoning") {
		t.Fatalf("missing or unsafe changes: %v", changes)
	}
	if adapted.Messages[3].ToolCalls[0].ID != "call-1" || adapted.Messages[4].ToolCallID != "call-1" || adapted.Messages[4].Content != "result" {
		t.Fatal("tool pairing changed")
	}
	built, _, err := NewOpenAIAdapter().BuildChatRequest(context.Background(), Route{UpstreamModel: "model"}, request)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(built.Body)
	for _, want := range []string{`"session_id":"synthetic-session"`, `"reasoning_content":"synthetic reasoning"`, `"thought_signature":"synthetic-signature"`, `"tool_call_id":"call-1"`} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("CPA history lost %s", want)
		}
	}
}

func stringJSON(value any) string { data, _ := json.Marshal(value); return string(data) }

func TestCompatibilityReasoningFallbackPreservesHistoryGuards(t *testing.T) {
	for _, protocol := range []string{ProtocolAnthropic, ProtocolGemini, ProtocolOpenAI} {
		for _, declaredUnsupported := range []bool{false, true} {
			t.Run(protocol+stringJSON(declaredUnsupported), func(t *testing.T) {
				effort := "minimal"
				if protocol == ProtocolGemini {
					effort = "high"
				}
				request := auditRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"`+effort+`"}`)
				route := Route{ID: 1, ProviderProtocol: protocol, UpstreamModel: "gemini-2.5-flash", Enabled: true, Available: true, ProviderStatus: "ready", ProviderAPIKey: "mock"}
				if declaredUnsupported {
					route.Capabilities.Reasoning = CapabilityUnsupported
				}
				plans := initialRouteAttempts([]Route{route}, request)
				if len(plans) != 1 {
					t.Fatalf("no best-effort route: %v", plans)
				}
				adapted, changes := plans[0].request, plans[0].changes
				if protocol == ProtocolOpenAI && !declaredUnsupported {
					if adapted.ReasoningEffort != effort {
						t.Fatal("OpenAI lost supported effort")
					}
					return
				}
				if adapted.ReasoningEffort != "" || plans[0].fallback == nil || len(changes) == 0 {
					t.Fatalf("effort not adapted: %+v %v", adapted, changes)
				}
				adapter, _ := NewAdapterRegistry(NewOpenAIAdapter(), NewGeminiAdapter(), NewAnthropicAdapter()).Get(protocol)
				if _, _, err := adapter.BuildChatRequest(context.Background(), route, adapted); err != nil {
					t.Fatal(err)
				}
				request.Messages = append(request.Messages, ChatMessage{Role: "assistant", ToolCalls: []ToolCall{{ID: "c", Type: "function", Function: ToolFunctionCall{Name: "f", Arguments: "{}"}}}}, ChatMessage{Role: "tool", ToolCallID: "c", Content: "result"})
				historyPlans := initialRouteAttempts([]Route{route}, request)
				if len(historyPlans) != 1 || historyPlans[0].fallback == nil {
					t.Fatal("tool history lost reasoning-only fallback")
				}
				if protocol != ProtocolOpenAI {
					if _, _, err := adapter.BuildChatRequest(context.Background(), route, historyPlans[0].request); err == nil {
						t.Fatal("reasoning fallback bypassed native signed-history validation")
					}
				}
				adapted, _ = degradeAdapterRequest(request, route)
				if adapted.ReasoningEffort != effort {
					t.Fatal("tool-history reasoning guard bypassed")
				}
			})
		}
	}
}

func TestCompatibilityReasoningMappingAppliedOnce(t *testing.T) {
	request := auditRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"high","response_format":{"type":"json_object"}}`)
	route := Route{ProviderProtocol: ProtocolGemini, UpstreamModel: "gemini-3-flash", ReasoningEffortMap: map[string]string{"high": "medium", "medium": "low"}}
	adapted, changes := degradeAdapterRequest(request, route)
	mapped, _ := mapReasoningEffortForRoute(adapted, route)
	if mapped.ReasoningEffort != "medium" || adapted.ReasoningEffort != "high" {
		t.Fatal("reasoning mapping applied twice")
	}
	if containsString(changes, "reasoning_effort:dropped_unsupported_for_gemini") {
		t.Fatal("supported mapped effort dropped")
	}
	_, _, err := NewGeminiAdapter().BuildChatRequest(context.Background(), route, mapped)
	if err != nil {
		t.Fatal(err)
	}
}

func TestCompatibilityToolDeclarationMetadataIsAudited(t *testing.T) {
	request := auditRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","cache_control":{"type":"ephemeral"},"function":{"name":"f","strict":true,"custom":{"secret":"synthetic"},"parameters":{"type":"object","properties":{"n":{"const":9007199254740993}}}}}]}`)
	for _, protocol := range []string{ProtocolGemini, ProtocolAnthropic} {
		if validateAdapterSemantics(request, protocol) == nil {
			t.Fatal("native declaration silently dropped metadata")
		}
		adapted, changes := degradeAdapterRequest(request, Route{ProviderProtocol: protocol})
		if len(changes) != 3 || strings.Contains(strings.Join(changes, " "), "synthetic") {
			t.Fatalf("unexpected metadata log: %v", changes)
		}
		if !strings.Contains(string(adapted.Tools[0]), `"const":9007199254740993`) || !strings.Contains(string(request.Tools[0]), `"strict":true`) {
			t.Fatal("schema or shared request changed")
		}
		if err := validateAdapterSemantics(adapted, protocol); err != nil {
			t.Fatal(err)
		}
	}
}

// The mock asserts the gateway's two-turn wire contract. It does not emulate
// CPA's cache or claim that a real upstream accepts a synthetic signature.
func TestCompatibilityOpenAIToolConversationRoundTrip(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(stringJSON(stream), func(t *testing.T) {
			assistant := `{"role":"assistant","content":null,"reasoning_content":"synthetic reasoning","tool_calls":[{"id":"call-cpa","type":"function","extra_content":{"google":{"thought_signature":"synthetic-signature"}},"function":{"name":"lookup","arguments":"{\"n\":9007199254740993}"}}]}`
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				if !strings.Contains(string(body), `"session_id":"synthetic-session"`) {
					t.Error("session identity lost")
				}
				var request ChatRequest
				if err := json.Unmarshal(body, &request); err != nil {
					t.Error(err)
				}
				if len(request.Messages) > 1 {
					for _, want := range []string{`"content":null`, `"reasoning_content":"synthetic reasoning"`, `"thought_signature":"synthetic-signature"`, `"tool_call_id":"call-cpa"`, `9007199254740993`} {
						if !strings.Contains(string(body), want) {
							t.Errorf("second turn lost %s", want)
						}
					}
					io.WriteString(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"finished"},"finish_reason":"stop"}]}`)
					return
				}
				if stream {
					w.Header().Set("Content-Type", "text/event-stream")
					io.WriteString(w, `data: {"choices":[{"index":0,"delta":`+assistant+`,"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n")
				} else {
					io.WriteString(w, `{"choices":[{"index":0,"message":`+assistant+`,"finish_reason":"tool_calls"}]}`)
				}
			}))
			defer up.Close()
			g := testServer(t, testStore(t)).gateway
			route := Route{ProviderProtocol: ProtocolOpenAI, ProviderBaseURL: up.URL, UpstreamModel: "gemini-3-flash", Enabled: true, Available: true, ProviderStatus: "ready", ProviderAPIKey: "mock"}
			request := auditRequest(t, `{"model":"m","session_id":"synthetic-session","messages":[{"role":"user","content":"lookup"}]}`)
			var returned json.RawMessage
			if stream {
				request.Stream = true
				w := httptest.NewRecorder()
				if _, _, _, _, _, err := g.ExecuteStream(context.Background(), w, request, []Route{route}); err != nil {
					t.Fatal(err)
				}
				data := strings.TrimPrefix(strings.Split(w.Body.String(), "\n\n")[0], "data: ")
				var event struct {
					Choices []struct {
						Delta json.RawMessage `json:"delta"`
					} `json:"choices"`
				}
				if err := json.Unmarshal([]byte(data), &event); err != nil {
					t.Fatal(err)
				}
				returned = event.Choices[0].Delta
			} else {
				result, _, err := g.ExecuteNonStream(context.Background(), request, []Route{route})
				if err != nil {
					t.Fatal(err)
				}
				var completion struct {
					Choices []struct {
						Message json.RawMessage `json:"message"`
					} `json:"choices"`
				}
				if err := json.Unmarshal(result.payload, &completion); err != nil {
					t.Fatal(err)
				}
				returned = completion.Choices[0].Message
			}
			second := auditRequest(t, `{"model":"m","session_id":"synthetic-session","messages":[{"role":"user","content":"lookup"},`+string(returned)+`,{"role":"tool","tool_call_id":"call-cpa","content":"found"}]}`)
			result, _, err := g.ExecuteNonStream(context.Background(), second, []Route{route})
			if err != nil || result.text != "finished" {
				t.Fatalf("tool continuation failed: %s %v", result.text, err)
			}
		})
	}
}

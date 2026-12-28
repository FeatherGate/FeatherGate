package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func officialTestRequest() ChatRequest {
	return ChatRequest{Model: "public-alias", Messages: []ChatMessage{{Role: "user", Content: "hello"}}, Raw: map[string]json.RawMessage{}}
}

func officialTestRoute(base, upstream string) Route {
	return Route{Alias: "public-alias", ProviderProtocol: ProtocolOpenAI, ProviderBaseURL: base, UpstreamModel: upstream}
}

func officialTestWire(t *testing.T, route Route, in ChatRequest) (map[string]json.RawMessage, []string) {
	t.Helper()
	req, changes, err := (&OpenAIAdapter{}).BuildChatRequest(context.Background(), route, in)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { req.Body.Close() })
	var body map[string]json.RawMessage
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if req.URL.Path != "/v1/chat/completions" {
		t.Fatalf("request path = %q", req.URL.Path)
	}
	if in.Stream && req.Header.Get("Accept") != "text/event-stream" {
		t.Fatalf("stream Accept = %q", req.Header.Get("Accept"))
	}
	return body, changes
}

func TestOfficialOpenAIBaseURLScope(t *testing.T) {
	for _, base := range []string{"", "https://api.openai.com", "https://api.openai.com/v1", "https://api.openai.com:443/v1"} {
		if !isOfficialOpenAIBaseURL(base) {
			t.Errorf("official base rejected: %q", base)
		}
	}
	for _, base := range []string{"http://api.openai.com/v1", "https://api.openai.com:8443/v1", "https://api.openai.com.evil.test/v1", "https://openai.com/v1", "https://gateway.test/api.openai.com/v1", "https://api-openai.com/v1", "https://user@api.openai.com/v1", "not a URL"} {
		if isOfficialOpenAIBaseURL(base) {
			t.Errorf("nonofficial base accepted: %q", base)
		}
	}
}

func TestOfficialOpenAIChatWireNormalization(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, model := range []string{"gpt-6.1-sol", "gpt-6.1-terra"} {
			t.Run(model+map[bool]string{false: "/nonstream", true: "/stream"}[stream], func(t *testing.T) {
				in := officialTestRequest()
				in.Stream, in.ReasoningEffort = stream, "high"
				in.Raw = map[string]json.RawMessage{"max_tokens": json.RawMessage(`640`), "temperature": json.RawMessage(`0.4`), "top_p": json.RawMessage(`0.9`), "logprobs": json.RawMessage(`true`), "top_logprobs": json.RawMessage(`2`), "user": json.RawMessage(`"customer"`)}
				before, _ := json.Marshal(in.Raw)
				body, changes := officialTestWire(t, officialTestRoute("https://api.openai.com/v1", model), in)
				for _, key := range []string{"max_tokens", "temperature", "top_p", "logprobs", "top_logprobs"} {
					if _, exists := body[key]; exists {
						t.Errorf("unsupported field %s remained in body", key)
					}
					if !strings.Contains(strings.Join(changes, " "), key) {
						t.Errorf("normalization of %s missing from audit: %v", key, changes)
					}
				}
				if string(body["max_completion_tokens"]) != "640" || string(body["model"]) != `"`+model+`"` || string(body["reasoning_effort"]) != `"high"` || string(body["user"]) != `"customer"` {
					t.Fatalf("unexpected wire body: %s", mustOfficialTestJSON(t, body))
				}
				if string(body["stream"]) != map[bool]string{false: "false", true: "true"}[stream] {
					t.Fatalf("wire stream = %s", body["stream"])
				}
				after, _ := json.Marshal(in.Raw)
				if string(after) != string(before) || in.Model != "public-alias" || in.Messages[0].Content != "hello" {
					t.Fatal("BuildChatRequest mutated caller input")
				}
			})
		}
	}
}

func mustOfficialTestJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestOfficialOpenAIChatTokenLimits(t *testing.T) {
	for _, tc := range []struct {
		name, legacy, modern, want string
		wantErr                    bool
	}{
		{name: "legacy", legacy: "128", want: "128"},
		{name: "modern", modern: "128", want: "128"},
		{name: "equal", legacy: "128", modern: "128", want: "128"},
		{name: "conflicting", legacy: "128", modern: "129", wantErr: true},
		{name: "null-legacy", legacy: "null", modern: "128", want: "128"},
		{name: "null-modern", legacy: "128", modern: "null", want: "128"},
		{name: "both-null", legacy: "null", modern: "null"},
		{name: "neither"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := officialTestRequest()
			if tc.legacy != "" {
				in.Raw["max_tokens"] = json.RawMessage(tc.legacy)
			}
			if tc.modern != "" {
				in.Raw["max_completion_tokens"] = json.RawMessage(tc.modern)
			}
			req, _, err := (&OpenAIAdapter{}).BuildChatRequest(context.Background(), officialTestRoute("https://api.openai.com/v1", "other-chat-model"), in)
			if tc.wantErr {
				if err == nil {
					req.Body.Close()
					t.Fatal("conflicting limits accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer req.Body.Close()
			var body map[string]json.RawMessage
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if _, exists := body["max_tokens"]; exists || string(body["max_completion_tokens"]) != tc.want {
				t.Fatalf("limits = %s", mustOfficialTestJSON(t, body))
			}
		})
	}
	for _, key := range []string{"max_tokens", "max_completion_tokens"} {
		for _, malformed := range []string{`0`, `-1`, `1.5`, `"128"`, `true`, `{}`, `[]`, `9223372036854775808`} {
			t.Run(key+"/"+malformed, func(t *testing.T) {
				in := officialTestRequest()
				in.Raw[key] = json.RawMessage(malformed)
				req, _, err := (&OpenAIAdapter{}).BuildChatRequest(context.Background(), officialTestRoute("https://api.openai.com/v1", "gpt-6.1-sol"), in)
				if err == nil {
					req.Body.Close()
					t.Fatalf("malformed %s accepted: %s", key, malformed)
				}
			})
		}
	}
}

func TestOfficialOpenAITerraNonePreservesSampling(t *testing.T) {
	in := officialTestRequest()
	in.ReasoningEffort = "none"
	in.Raw = map[string]json.RawMessage{"temperature": json.RawMessage(`0.3`), "top_p": json.RawMessage(`0.8`), "logprobs": json.RawMessage(`true`), "top_logprobs": json.RawMessage(`3`)}
	body, changes := officialTestWire(t, officialTestRoute("https://api.openai.com/v1", "gpt-6.1-terra"), in)
	for key, want := range in.Raw {
		if string(body[key]) != string(want) {
			t.Errorf("terra none changed %s to %s", key, body[key])
		}
	}
	if len(changes) != 0 {
		t.Fatalf("unnecessary changes recorded: %v", changes)
	}
}

func TestOfficialOpenAISamplingExceptionRequiresTerraAndExplicitNone(t *testing.T) {
	for _, tc := range []struct{ model, effort string }{
		{"gpt-6.1-sol", "none"},
		{"gpt-6.1-sol", ""},
		{"gpt-6.1-terra", ""},
	} {
		t.Run(tc.model+"/"+tc.effort, func(t *testing.T) {
			in := officialTestRequest()
			in.ReasoningEffort = tc.effort
			in.Raw["temperature"] = json.RawMessage(`0.3`)
			in.Raw["top_p"] = json.RawMessage(`0.8`)
			body, changes := officialTestWire(t, officialTestRoute("https://api.openai.com/v1", tc.model), in)
			if _, exists := body["temperature"]; exists {
				t.Fatal("temperature retained outside terra explicit none")
			}
			if _, exists := body["top_p"]; exists || len(changes) < 2 {
				t.Fatalf("sampling cleanup or audit missing: body=%s changes=%v", mustOfficialTestJSON(t, body), changes)
			}
		})
	}
}

func TestOfficialOpenAIProfilesUseExactUpstreamIdentity(t *testing.T) {
	for _, tc := range []struct{ base, upstream string }{
		{"https://third-party.test/v1", "gpt-6.1-sol"},
		{"https://api.openai.com.evil.test/v1", "gpt-6.1-terra"},
		{"https://api.openai.com/v1", "gpt-6.1-sol-preview"},
		{"https://api.openai.com/v1", "prefix-gpt-6.1-terra"},
	} {
		t.Run(tc.base+"/"+tc.upstream, func(t *testing.T) {
			in := officialTestRequest()
			in.Model = "gpt-6.1-sol"
			in.Raw["temperature"] = json.RawMessage(`0.6`)
			body, _ := officialTestWire(t, officialTestRoute(tc.base, tc.upstream), in)
			if string(body["temperature"]) != "0.6" {
				t.Fatal("profile matched alias, lookalike, or nonofficial host")
			}
			if !isOfficialOpenAIBaseURL(tc.base) {
				in.Raw["max_tokens"] = json.RawMessage(`17`)
				in.Raw["max_completion_tokens"] = json.RawMessage(`19`)
				body, changes := officialTestWire(t, officialTestRoute(tc.base, tc.upstream), in)
				if string(body["max_tokens"]) != "17" || string(body["max_completion_tokens"]) != "19" || len(changes) != 0 {
					t.Fatalf("nonofficial limits changed: %s %v", mustOfficialTestJSON(t, body), changes)
				}
			}
		})
	}
}

func TestOfficialOpenAIChatRejectsToolUseForDocumentedProfiles(t *testing.T) {
	for _, model := range []string{"gpt-6.1-sol", "gpt-6.1-terra"} {
		for _, kind := range []string{"tools", "assistant-call", "tool-result"} {
			t.Run(model+"/"+kind, func(t *testing.T) {
				in := officialTestRequest()
				switch kind {
				case "tools":
					in.Tools = []json.RawMessage{json.RawMessage(`{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}`)}
				case "assistant-call":
					in.Messages = []ChatMessage{{Role: "assistant", ToolCalls: []ToolCall{{ID: "call-1", Type: "function", Function: ToolFunctionCall{Name: "lookup", Arguments: "{}"}}}}}
				case "tool-result":
					in.Messages = []ChatMessage{{Role: "tool", ToolCallID: "call-1", Content: "result"}}
				}
				req, _, err := (&OpenAIAdapter{}).BuildChatRequest(context.Background(), officialTestRoute("https://api.openai.com/v1", model), in)
				if err == nil {
					req.Body.Close()
					t.Fatal("Chat Completions silently accepted Responses-only tools")
				}
				if !strings.Contains(strings.ToLower(err.Error()), "responses") {
					t.Fatalf("error does not direct caller to Responses: %v", err)
				}
			})
		}
	}
}

type officialTestRoundTripper func(*http.Request) (*http.Response, error)

func (f officialTestRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func officialTestDiscoveryClient(t *testing.T) *http.Client {
	t.Helper()
	return &http.Client{Transport: officialTestRoundTripper(func(req *http.Request) (*http.Response, error) {
		if req.URL.Hostname() != "api.openai.com" || req.Method != http.MethodGet {
			t.Fatalf("unexpected synthetic discovery request: %s %s", req.Method, req.URL)
		}
		var body string
		if req.URL.Path == "/v1/models" {
			body = `{"object":"list","data":[{"id":"gpt-6.1-sol","object":"model"},{"id":"gpt-6.1-terra","object":"model"},{"id":"unknown-chat","object":"model"},{"id":"text-embedding-3-small","object":"model"}]}`
		} else {
			id := strings.TrimPrefix(req.URL.Path, "/v1/models/")
			if id == req.URL.Path || id == "" {
				t.Fatalf("unexpected detail path: %s", req.URL.Path)
			}
			body = `{"id":"` + id + `","object":"model"}`
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})}
}

func officialTestAssertDocumentedModel(t *testing.T, model DiscoveredModel) {
	t.Helper()
	metadata := normalizeModelMetadata(model.Metadata)
	if metadata.contextWindow == nil || *metadata.contextWindow != 1_050_000 || metadata.maxOutput == nil || *metadata.maxOutput != 128_000 {
		t.Fatalf("documented token limits missing for %s: %s", model.ID, model.Metadata)
	}
	want := []string{"low", "medium", "high", "xhigh", "max"}
	if model.ID == "gpt-6.1-terra" {
		want = append(want, "none")
	}
	want, _ = normalizeReasoningEfforts(want)
	if metadata.reasoningEfforts == nil || !reflect.DeepEqual(*metadata.reasoningEfforts, want) {
		t.Fatalf("reasoning efforts for %s = %v, want %v", model.ID, metadata.reasoningEfforts, want)
	}
	caps := model.Capabilities
	if caps.Chat != CapabilitySupported || caps.Streaming != CapabilitySupported || caps.Reasoning != CapabilitySupported || caps.InputText != CapabilitySupported || caps.InputImage != CapabilitySupported || caps.OutputText != CapabilitySupported || caps.Tools != CapabilityUnsupported || caps.InputAudio != CapabilityUnsupported || caps.OutputImage != CapabilityUnsupported {
		t.Fatalf("documented capabilities for %s = %#v", model.ID, caps)
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(model.Metadata, &root); err != nil {
		t.Fatal(err)
	}
	var provenance map[string]json.RawMessage
	if json.Unmarshal(root["gateway_documented_profile"], &provenance) != nil || len(provenance) == 0 {
		t.Fatalf("documentation provenance missing: %s", model.Metadata)
	}
}

func TestOfficialOpenAISparseDiscoveryAndDetailAreEnriched(t *testing.T) {
	seedOfficialDocumentationFixture(t)
	p := Provider{Protocol: ProtocolOpenAI, BaseURL: "https://api.openai.com/v1"}
	adapter, client := &OpenAIAdapter{}, officialTestDiscoveryClient(t)
	result, err := adapter.Discover(context.Background(), p, client)
	if err != nil || !result.Authoritative || len(result.Models) != 4 {
		t.Fatalf("discovery = %#v, err = %v", result, err)
	}
	for _, model := range result.Models {
		if model.ID == "gpt-6.1-sol" || model.ID == "gpt-6.1-terra" {
			officialTestAssertDocumentedModel(t, model)
		} else {
			metadata := normalizeModelMetadata(model.Metadata)
			if metadata.contextWindow != nil || metadata.maxOutput != nil || metadata.reasoningEfforts != nil || model.Capabilities.Chat == CapabilitySupported {
				t.Fatalf("unknown or embedding model received chat profile: %#v", model)
			}
		}
		detail, err := adapter.DiscoverModel(context.Background(), p, model.ID, client)
		if err != nil {
			t.Fatal(err)
		}
		if model.ID == "gpt-6.1-sol" || model.ID == "gpt-6.1-terra" {
			officialTestAssertDocumentedModel(t, detail)
		} else if normalizeModelMetadata(detail.Metadata).contextWindow != nil || detail.Capabilities.Chat == CapabilitySupported {
			t.Fatalf("unknown detail received documented profile: %#v", detail)
		}
	}
}

func TestOfficialOpenAIDocumentedDefaultsPreserveUpstreamMetadata(t *testing.T) {
	seedOfficialDocumentationFixture(t)
	p := Provider{Protocol: ProtocolOpenAI, BaseURL: "https://api.openai.com/v1"}
	original := DiscoveredModel{ID: "gpt-6.1-terra", Metadata: json.RawMessage(`{"id":"gpt-6.1-terra","context_window":32000,"max_output_tokens":4000,"supported_reasoning_efforts":["low"],"owner_note":"keep"}`), Capabilities: Capabilities{Chat: CapabilityUnsupported, Tools: CapabilitySupported}}
	before := string(original.Metadata)
	got := enrichOfficialOpenAIModel(p, original)
	metadata := normalizeModelMetadata(got.Metadata)
	if metadata.contextWindow == nil || *metadata.contextWindow != 32000 || metadata.maxOutput == nil || *metadata.maxOutput != 4000 || metadata.reasoningEfforts == nil || !reflect.DeepEqual(*metadata.reasoningEfforts, []string{"low"}) {
		t.Fatalf("explicit upstream metadata overwritten: %s", got.Metadata)
	}
	if got.Capabilities.Chat != CapabilityUnsupported || got.Capabilities.Tools != CapabilitySupported || !strings.Contains(string(got.Metadata), `"owner_note":"keep"`) {
		t.Fatalf("explicit capabilities or metadata overwritten: %#v", got)
	}
	if string(original.Metadata) != before {
		t.Fatal("enrichment mutated input metadata")
	}
	for _, tc := range []struct{ base, id string }{{"https://third-party.test/v1", "gpt-6.1-terra"}, {"https://api.openai.com/v1", "gpt-6.1-terra-preview"}} {
		in := DiscoveredModel{ID: tc.id, Metadata: json.RawMessage(`{"id":"` + tc.id + `"}`), Capabilities: unknownCapabilities()}
		out := enrichOfficialOpenAIModel(Provider{Protocol: ProtocolOpenAI, BaseURL: tc.base}, in)
		if !isOfficialOpenAIBaseURL(tc.base) && !reflect.DeepEqual(out, in) {
			t.Fatalf("enriched nonofficial model: %#v", out)
		}
		if isOfficialOpenAIBaseURL(tc.base) && (normalizeModelMetadata(out.Metadata).contextWindow != nil || out.Capabilities.Chat == CapabilitySupported) {
			t.Fatalf("invented unsupported model specifications: %#v", out)
		}
	}
}

func TestOfficialOpenAIDocumentedRouteInheritanceAndManualOverrides(t *testing.T) {
	seedOfficialDocumentationFixture(t)
	store, ctx := testStore(t), context.Background()
	p, err := store.CreateProvider(ctx, ProviderInput{Name: "official-metadata", Protocol: ProtocolOpenAI, BaseURL: "https://api.openai.com/v1", APIKey: "synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	model := enrichOfficialOpenAIModel(p, DiscoveredModel{ID: "gpt-6.1-sol", Metadata: json.RawMessage(`{"id":"gpt-6.1-sol"}`), Capabilities: unknownCapabilities()})
	apply := func() {
		t.Helper()
		if err := store.ApplyDiscovery(ctx, p, DiscoveryResult{Authoritative: true, HTTPStatus: 200, Models: []DiscoveredModel{model}}, "test", time.Now(), nil); err != nil {
			t.Fatal(err)
		}
	}
	apply()
	models, err := store.ListProviderModels(ctx, p.ID)
	if err != nil || len(models) != 1 {
		t.Fatalf("models = %v, err = %v", models, err)
	}
	in := RouteInput{ProviderModelID: models[0].ID, Alias: "documented-route", Enabled: true, PublicVisible: true, CostType: "free"}
	route, err := store.CreateRoute(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if route.ContextWindowTokens == nil || *route.ContextWindowTokens != 1_050_000 || route.MaxOutputTokens == nil || *route.MaxOutputTokens != 128_000 || route.MetadataSources.ContextWindow != "documentation" || route.MetadataSources.MaxOutput != "documentation" || route.MetadataSources.ReasoningEfforts != "documentation" {
		t.Fatalf("documented inheritance lost values or provenance: %#v", route)
	}
	window, output, chat := int64(64000), int64(8000), CapabilityUnknown
	efforts := []string{"low"}
	in.ContextWindowTokens, in.MaxOutputTokens, in.SupportedReasoningEfforts = &window, &output, &efforts
	in.CapabilityOverrides = &CapabilityOverrides{Chat: &chat}
	if _, err := store.UpdateRoute(ctx, route.ID, in); err != nil {
		t.Fatal(err)
	}
	apply()
	route, err = store.Route(ctx, route.ID)
	if err != nil || route.ContextWindowTokens == nil || *route.ContextWindowTokens != window || route.MaxOutputTokens == nil || *route.MaxOutputTokens != output || route.SupportedReasoningEfforts == nil || !reflect.DeepEqual(*route.SupportedReasoningEfforts, efforts) || route.Capabilities.Chat != CapabilityUnknown || route.MetadataSources.ContextWindow != "manual" || route.MetadataSources.MaxOutput != "manual" || route.MetadataSources.ReasoningEfforts != "manual" {
		t.Fatalf("sync overwrote manual overrides: %#v, err = %v", route, err)
	}
}

func TestOfficialOpenAIPlaygroundStrictUpstream(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(map[bool]string{false: "nonstream", true: "stream"}[stream], func(t *testing.T) {
			server := testServer(t, testStore(t))
			t.Cleanup(server.CloseUpstreams)
			calls := 0
			server.gateway.httpClient(10 * time.Second).Transport = officialTestRoundTripper(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.Method != http.MethodPost || req.URL.String() != "https://api.openai.com/v1/chat/completions" {
					t.Fatalf("unexpected strict upstream request: %s %s", req.Method, req.URL)
				}
				var body map[string]json.RawMessage
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				for _, field := range []string{"max_tokens", "temperature", "top_p"} {
					if _, exists := body[field]; exists {
						t.Fatalf("strict upstream received unsupported field %s: %s", field, mustOfficialTestJSON(t, body))
					}
				}
				if string(body["model"]) != `"gpt-6.1-sol"` || string(body["max_completion_tokens"]) != "1024" || string(body["stream"]) != map[bool]string{false: "false", true: "true"}[stream] {
					t.Fatalf("strict upstream received wrong model, limit, or stream: %s", mustOfficialTestJSON(t, body))
				}
				contentType := "application/json"
				payload := `{"id":"strict-official","object":"chat.completion","model":"gpt-6.1-sol","choices":[{"index":0,"message":{"role":"assistant","content":"strict-ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":2,"total_tokens":6}}`
				if stream {
					contentType = "text/event-stream"
					payload = "data: " + `{"id":"strict-official","object":"chat.completion.chunk","model":"gpt-6.1-sol","choices":[{"index":0,"delta":{"role":"assistant","content":"strict-ok"},"finish_reason":null}]}` + "\n\n" +
						"data: " + `{"id":"strict-official","object":"chat.completion.chunk","model":"gpt-6.1-sol","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":2,"total_tokens":6}}` + "\n\ndata: [DONE]\n\n"
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{contentType}}, Body: io.NopCloser(strings.NewReader(payload)), Request: req}, nil
			})
			requestJSON := mustOfficialTestJSON(t, map[string]any{"model": "gpt-6.1-sol", "messages": []map[string]string{{"role": "user", "content": "hello"}}, "stream": stream, "max_tokens": 1024, "temperature": 0.7, "top_p": 1})
			body := mustOfficialTestJSON(t, playgroundInput{TargetType: "temporary", BaseURL: "https://api.openai.com/v1", Protocol: ProtocolOpenAI, APIKey: "synthetic", Request: json.RawMessage(requestJSON)})
			response := httptest.NewRecorder()
			server.adminPlayground(response, httptest.NewRequest(http.MethodPost, "/admin/api/tools/playground", strings.NewReader(body)))
			var result struct {
				Success  bool         `json:"success"`
				Text     string       `json:"text"`
				Attempts []AttemptLog `json:"attempts"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || response.Code != http.StatusOK || !result.Success || result.Text != "strict-ok" || calls != 1 || len(result.Attempts) != 1 {
				t.Fatalf("strict Playground response status=%d calls=%d body=%s err=%v", response.Code, calls, response.Body.String(), err)
			}
			changes := strings.Join(result.Attempts[0].ParameterChanges, " ")
			for _, field := range []string{"max_tokens", "max_completion_tokens", "temperature", "top_p"} {
				if !strings.Contains(changes, field) {
					t.Errorf("Playground attempt did not report %s normalization: %v", field, result.Attempts[0].ParameterChanges)
				}
			}
		})
	}
}

func TestOfficialOpenAIModelRefreshPreservesActualMetadataAndSources(t *testing.T) {
	seedOfficialDocumentationFixture(t)
	for _, method := range []string{"detail", "unmanaged-discovery"} {
		for _, scenario := range []string{"actual-then-sparse", "documented-then-actual-aliases"} {
			t.Run(method+"/"+scenario, func(t *testing.T) {
				store, ctx := testStore(t), context.Background()
				provider, err := store.CreateProvider(ctx, ProviderInput{Name: "official-refresh", Protocol: ProtocolOpenAI, BaseURL: "https://api.openai.com/v1", APIKey: "synthetic"})
				if err != nil {
					t.Fatal(err)
				}
				model, err := store.AddManualModel(ctx, provider.ID, "gpt-6.1-terra")
				if err != nil {
					t.Fatal(err)
				}
				makeDetail := func(raw string) DiscoveredModel {
					return enrichOfficialOpenAIModel(provider, DiscoveredModel{ID: "gpt-6.1-terra", Metadata: json.RawMessage(raw), Capabilities: unknownCapabilities()})
				}
				initial := `{"id":"gpt-6.1-terra"}`
				incoming := `{"id":"gpt-6.1-terra","context_window":32000,"output_token_limit":4000,"reasoning_efforts":["low"],"capabilities":{"input_image":false}}`
				if scenario == "actual-then-sparse" {
					initial = `{"id":"gpt-6.1-terra","context_window_tokens":32000,"max_output_tokens":4000,"supported_reasoning_efforts":["low"],"supports_image_input":false}`
					incoming = `{"id":"gpt-6.1-terra"}`
				}
				if _, err := store.ApplyModelDetail(ctx, provider, model.ID, makeDetail(initial)); err != nil {
					t.Fatal(err)
				}
				input := RouteInput{ProviderModelID: model.ID, Alias: "refresh-route", Enabled: true, PublicVisible: true, CostType: "free"}
				route, err := store.CreateRoute(ctx, input)
				if err != nil {
					t.Fatal(err)
				}
				refresh := func() {
					t.Helper()
					detail := makeDetail(incoming)
					if method == "detail" {
						if _, err := store.ApplyModelDetail(ctx, provider, model.ID, detail); err != nil {
							t.Fatal(err)
						}
					} else if err := store.ApplyDiscovery(ctx, provider, DiscoveryResult{Authoritative: true, HTTPStatus: http.StatusOK, Models: []DiscoveredModel{detail}}, "test", time.Now(), nil); err != nil {
						t.Fatal(err)
					}
				}
				refresh()
				route, err = store.Route(ctx, route.ID)
				if err != nil {
					t.Fatal(err)
				}
				if route.ContextWindowTokens == nil || *route.ContextWindowTokens != 32000 || route.MaxOutputTokens == nil || *route.MaxOutputTokens != 4000 || route.SupportedReasoningEfforts == nil || !reflect.DeepEqual(*route.SupportedReasoningEfforts, []string{"low"}) || route.Capabilities.InputImage != CapabilityUnsupported {
					t.Fatalf("refresh lost actual metadata: %#v", route)
				}
				for field, source := range map[string]string{"context": route.MetadataSources.ContextWindow, "output": route.MetadataSources.MaxOutput, "efforts": route.MetadataSources.ReasoningEfforts, "image": route.MetadataSources.InputImage} {
					if source != "upstream" {
						t.Errorf("actual %s source = %q, want upstream", field, source)
					}
				}
				if route.MetadataSources.Streaming != "documentation" || route.MetadataSources.Tools != "documentation" {
					t.Fatalf("remaining documented capabilities lost provenance: %#v", route.MetadataSources)
				}
				stored, err := store.ProviderModel(ctx, provider.ID, model.ID)
				if err != nil {
					t.Fatal(err)
				}
				var metadata struct {
					Profile struct {
						Fields map[string]bool `json:"fields"`
					} `json:"gateway_documented_profile"`
				}
				if err := json.Unmarshal(stored.Metadata, &metadata); err != nil {
					t.Fatal(err)
				}
				for _, field := range []string{"context_window", "max_output", "reasoning_efforts", "input_image"} {
					if metadata.Profile.Fields[field] {
						t.Errorf("actual %s still marked as documentation: %s", field, stored.Metadata)
					}
				}
				window, output, image := int64(64000), int64(8000), CapabilitySupported
				efforts := []string{"high"}
				input.ContextWindowTokens, input.MaxOutputTokens, input.SupportedReasoningEfforts = &window, &output, &efforts
				input.CapabilityOverrides = &CapabilityOverrides{InputImage: &image}
				if _, err := store.UpdateRoute(ctx, route.ID, input); err != nil {
					t.Fatal(err)
				}
				refresh()
				route, err = store.Route(ctx, route.ID)
				if err != nil || route.ContextWindowTokens == nil || *route.ContextWindowTokens != window || route.MaxOutputTokens == nil || *route.MaxOutputTokens != output || route.SupportedReasoningEfforts == nil || !reflect.DeepEqual(*route.SupportedReasoningEfforts, efforts) || route.Capabilities.InputImage != image || route.MetadataSources.ContextWindow != "manual" || route.MetadataSources.MaxOutput != "manual" || route.MetadataSources.ReasoningEfforts != "manual" || route.MetadataSources.InputImage != "manual" {
					t.Fatalf("metadata refresh overwrote manual route: %#v, err=%v", route, err)
				}
			})
		}
	}
}

func TestOfficialOpenAIExecutorsRejectInvalidLimitsBeforeDispatch(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, invalid := range []string{"zero", "conflicting"} {
			t.Run(map[bool]string{false: "nonstream", true: "stream"}[stream]+"/"+invalid, func(t *testing.T) {
				server := testServer(t, testStore(t))
				t.Cleanup(server.CloseUpstreams)
				dispatches := 0
				server.gateway.httpClient(10 * time.Second).Transport = officialTestRoundTripper(func(req *http.Request) (*http.Response, error) {
					dispatches++
					return nil, errors.New("invalid token limit reached synthetic transport")
				})
				in := officialTestRequest()
				in.Stream = stream
				in.Raw["max_tokens"] = json.RawMessage(`0`)
				if invalid == "conflicting" {
					in.Raw["max_tokens"] = json.RawMessage(`1024`)
					in.Raw["max_completion_tokens"] = json.RawMessage(`2048`)
				}
				route := officialTestRoute("https://api.openai.com/v1", "gpt-6.1-sol")
				route.Enabled, route.Available, route.ProviderStatus, route.ProviderAPIKey = true, true, "ready", "synthetic"
				route.Capabilities = unknownCapabilities()
				var err error
				if stream {
					_, _, _, _, _, err = server.gateway.ExecuteStream(context.Background(), httptest.NewRecorder(), in, []Route{route})
				} else {
					_, _, err = server.gateway.ExecuteNonStream(context.Background(), in, []Route{route})
				}
				var apiErr *APIError
				if !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest || dispatches != 0 {
					t.Fatalf("invalid %s limit: error=%v typed=%#v dispatches=%d; want typed 400 before dispatch", invalid, err, apiErr, dispatches)
				}
			})
		}
	}
}

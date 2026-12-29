package app

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A probe must work with no store, business request or downstream key.
func newProbeTransportServer(t *testing.T) *Server {
	t.Helper()
	var logs bytes.Buffer
	registry := NewBuiltinAdapterRegistry()
	g, err := NewGateway(nil, registry, true, "", false, log.New(&logs, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if logs.Len() != 0 || len(g.cooldowns.snapshot()) != 0 {
			t.Error("probe changed business logs or cooldown state")
		}
	})
	return &Server{gateway: g, adapters: registry}
}

func probeTransportRoute(protocol, baseURL string) Route {
	return Route{
		ID: 1, Enabled: true, Available: true, ProviderStatus: "ready",
		ProviderProtocol: protocol, ProviderBaseURL: baseURL, ProviderAPIKey: contractCredential,
		UpstreamModel: "native-model", Alias: "private-alias",
		CostType: "paid", InputPriceNano: int64ptr(1_000_000), OutputPriceNano: int64ptr(2_000_000),
	}
}

func checkProbeAuthentication(t *testing.T, req *http.Request, protocol string) {
	t.Helper()
	f := adapterFixtures[protocol]
	if strings.Contains(req.RequestURI, contractCredential) || req.Header.Get(f.authHeader) != f.authValue {
		t.Error("missing or misplaced authentication")
	}
	for _, key := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key"} {
		if key != f.authHeader && req.Header.Get(key) != "" {
			t.Error("unexpected authentication header")
		}
	}
	if protocol == ProtocolAnthropic && req.Header.Get("Anthropic-Version") != anthropicVersion {
		t.Error("missing Anthropic version")
	}
}

func TestHealthProbeTransportCatalog(t *testing.T) {
	for _, tc := range []struct {
		name, protocol, base, path, owner, body, status string
	}{
		{"openai", ProtocolOpenAI, "/v1/chat/completions", "/v1/models", "source",
			`{"has_more":true,"data":[{"id":"native-model","owned_by":"source"},{"id":"other","owned_by":"Source"}]}`, "ok"},
		{"duplicate owners", ProtocolOpenAI, "", "/models", "source",
			`{"data":[{"id":"native-model","owned_by":"source"},{"id":"native-model","owned_by":"other"}]}`, "invalid"},
		{"missing owner", ProtocolOpenAI, "", "/models", "source",
			`{"data":[{"id":"native-model","owned_by":"source"},{"id":"other"}]}`, "invalid"},
		{"error envelope", ProtocolOpenAI, "", "/models", "",
			`{"data":[{"id":"native-model"}],"error":{"message":"untrusted diagnostic"}}`, "invalid"},
		{"invalid", ProtocolOpenAI, "", "/models", "", `{"data":null}`, "invalid"},
		{"anthropic", ProtocolAnthropic, "/v1", "/v1/models?limit=1000", "",
			`{"data":[{"id":"native-model"}],"has_more":true,"last_id":"native-model"}`, "ok"},
		{"gemini", ProtocolGemini, "/v1beta", "/v1beta/models?pageSize=1000", "",
			`{"models":[{"name":"models/native-model","supportedGenerationMethods":["generateContent"]},{"name":"models/other","supportedGenerationMethods":["embedContent"]}],"nextPageToken":"more"}`, "ok"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newProbeTransportServer(t)
			var calls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				calls.Add(1)
				checkProbeAuthentication(t, req, tc.protocol)
				if req.Method != http.MethodGet || req.RequestURI != tc.path || req.Header.Get("Accept") != "application/json" {
					t.Error("unexpected catalog endpoint")
				}
				io.WriteString(w, tc.body)
			}))
			defer up.Close()
			p := Provider{Protocol: tc.protocol, BaseURL: up.URL + tc.base, APIKey: contractCredential, ModelOwner: tc.owner}
			names, result := s.probeCatalog(t.Context(), p)
			if result.Status != tc.status || result.HTTPStatus != 200 || calls.Load() != 1 {
				t.Fatalf("status=%s HTTP=%d calls=%d", result.Status, result.HTTPStatus, calls.Load())
			}
			if tc.status == "ok" && (len(names) != 1 || !names["native-model"]) || tc.status != "ok" && names != nil {
				t.Error("incorrect first-page evidence")
			}
		})
	}
}

func TestHealthProbeTransportText(t *testing.T) {
	for _, tc := range []struct {
		protocol, plain, stream string
	}{
		{ProtocolOpenAI,
			`{"choices":[{"index":0,"message":{"content":"OK"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`,
			diagnosticSSE(`{"choices":[{"index":0,"delta":{"content":"OK"}}]}`, `{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
				`{"choices":[],"usage":{"prompt_tokens":5,"completion_tokens":2}}`, "[DONE]")},
		{ProtocolAnthropic,
			`{"type":"message","content":[{"type":"text","text":"OK"}],"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":2}}`,
			diagnosticSSE(`{"type":"message_start","message":{"id":"m","usage":{"input_tokens":5}}}`,
				`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"OK"}}`, `{"type":"content_block_stop","index":0}`,
				`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`, `{"type":"message_stop"}`)},
		{ProtocolGemini,
			`{"candidates":[{"content":{"parts":[{"text":"OK"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":2}}`,
			diagnosticSSE(`{"candidates":[{"content":{"parts":[{"text":"OK"}]},"finishReason":"STOP"}]}`,
				`{"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":1,"thoughtsTokenCount":1}}`)},
	} {
		for _, stream := range []bool{false, true} {
			f := adapterFixtures[tc.protocol]
			mode, path, accept, reply, limit := "json", f.chatPath, "application/json", tc.plain, 8
			if stream {
				mode, path, accept, reply, limit = "sse", f.streamPath, "text/event-stream", tc.stream, 3
			}
			t.Run(tc.protocol+"/"+mode, func(t *testing.T) {
				s := newProbeTransportServer(t)
				var calls atomic.Int32
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					calls.Add(1)
					checkProbeAuthentication(t, req, tc.protocol)
					if req.Method != http.MethodPost || req.RequestURI != path || req.Header.Get("Accept") != accept {
						t.Error("unexpected Chat endpoint or response mode")
					}
					body, err := io.ReadAll(req.Body)
					var wire struct {
						Model     string        `json:"model"`
						Stream    bool          `json:"stream"`
						Messages  []ChatMessage `json:"messages"`
						MaxTokens int           `json:"max_tokens"`
						Config    struct {
							Max int `json:"maxOutputTokens"`
						} `json:"generationConfig"`
					}
					if err != nil || len(body) > 512 || json.Unmarshal(body, &wire) != nil {
						t.Error("invalid probe body")
					}
					for _, forbidden := range []string{contractCredential, "private-alias", "tools", "image", "audio", "fileData", "inlineData"} {
						if bytes.Contains(body, []byte(forbidden)) {
							t.Error("unexpected content in text probe")
						}
					}
					if tc.protocol == ProtocolGemini {
						if wire.Config.Max != limit || !bytes.Contains(body, []byte(`"text":`)) {
							t.Error("incorrect Gemini text or token limit")
						}
					} else if wire.Model != "native-model" || wire.Stream != stream || wire.MaxTokens != limit ||
						len(wire.Messages) != 1 || wire.Messages[0].Role != "user" {
						t.Error("incorrect Chat model, message or token limit")
					}
					w.Header().Set("Content-Type", accept)
					io.WriteString(w, reply)
				}))
				defer up.Close()
				route := probeTransportRoute(tc.protocol, up.URL)
				if stream {
					route.MaxOutputTokens = int64ptr(int64(limit))
				}
				if tc.protocol == ProtocolGemini {
					route.UpstreamModel = "models/native-model"
				}
				result := s.probeText(t.Context(), route, stream)
				if result.Status != "ok" || result.HTTPStatus != 200 || calls.Load() != 1 ||
					result.Tokens != 7 || result.CostNano == nil || *result.CostNano != 9 {
					t.Fatalf("status=%s HTTP=%d calls=%d tokens=%d", result.Status, result.HTTPStatus, calls.Load(), result.Tokens)
				}
			})
		}
	}
}

func TestHealthProbeTransportIncomplete(t *testing.T) {
	const text = `{"choices":[{"index":0,"delta":{"content":"OK"},"finish_reason":"stop"}]}`
	for _, tc := range []struct {
		name, protocol, body string
		stream               bool
	}{
		{"whitespace", ProtocolOpenAI, `{"choices":[{"message":{"content":" \n"},"finish_reason":"stop"}]}`, false},
		{"echoed user input", ProtocolOpenAI, `{"choices":[{"message":{"role":"user","content":"OK"},"finish_reason":"stop"}]}`, false},
		{"reasoning only", ProtocolOpenAI, `{"choices":[{"message":{"reasoning_content":"OK"},"finish_reason":"stop"}]}`, false},
		{"missing finish", ProtocolOpenAI, `{"choices":[{"message":{"content":"OK"}}]}`, false},
		{"truncated", ProtocolOpenAI, `{"choices":[{"message":{"content":"OK"},"finish_reason":"length"}]}`, false},
		{"error", ProtocolOpenAI, `{"error":{"message":"private"},"choices":[{"message":{"content":"OK"},"finish_reason":"stop"}]}`, false},
		{"refusal", ProtocolOpenAI, `{"choices":[{"message":{"content":"OK","refusal":"declined"},"finish_reason":"stop"}]}`, false},
		{"pause", ProtocolAnthropic, `{"type":"message","content":[{"type":"text","text":"OK"}],"stop_reason":"pause_turn"}`, false},
		{"hidden", ProtocolGemini, `{"candidates":[{"content":{"parts":[{"text":"OK","thought":true}]},"finishReason":"STOP"}]}`, false},
		{"done only", ProtocolOpenAI, diagnosticSSE("[DONE]"), true},
		{"missing terminal", ProtocolOpenAI, diagnosticSSE(text), true},
		{"finish missing", ProtocolOpenAI, diagnosticSSE(`{"choices":[{"index":0,"delta":{"content":"OK"}}]}`, "[DONE]"), true},
		{"late error", ProtocolOpenAI, diagnosticSSE(text, `{"error":{"message":"private"}}`, "[DONE]"), true},
		{"partial anthropic", ProtocolAnthropic, adapterFixtures[ProtocolAnthropic].interrupted, true},
		{"partial gemini", ProtocolGemini, adapterFixtures[ProtocolGemini].interrupted, true},
		{"tools in message", ProtocolAnthropic, adapterFixtures[ProtocolAnthropic].completion, false},
		{"tools in stream", ProtocolGemini, adapterFixtures[ProtocolGemini].stream, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newProbeTransportServer(t)
			var calls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				calls.Add(1)
				io.WriteString(w, tc.body)
			}))
			defer up.Close()
			result := s.probeText(t.Context(), probeTransportRoute(tc.protocol, up.URL), tc.stream)
			if result.Status != "incomplete" || result.HTTPStatus != 200 || calls.Load() != 1 {
				t.Fatalf("status=%s HTTP=%d calls=%d", result.Status, result.HTTPStatus, calls.Load())
			}
		})
	}
}

func TestHealthProbeTransportSingleDispatch(t *testing.T) {
	for _, status := range []int{302, 307, 401, 404, 429, 500, 503} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			s := newProbeTransportServer(t)
			var calls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				calls.Add(1)
				w.Header().Set("Location", "/never-follow")
				w.Header().Set("Retry-After", "65")
				w.WriteHeader(status)
				io.WriteString(w, contractCredential+" private diagnostic")
			}))
			defer up.Close()
			p := Provider{Protocol: ProtocolOpenAI, BaseURL: up.URL, APIKey: contractCredential}
			names, result := s.probeCatalog(t.Context(), p)
			want := healthProbeResult{Status: "http_error", HTTPStatus: status, RetryAfter: 65 * time.Second}
			if names != nil || result != want || calls.Load() != 1 {
				t.Fatal("catalog retried, followed a redirect or leaked error details")
			}
			result = s.probeText(t.Context(), probeTransportRoute(p.Protocol, up.URL), true)
			if result != want || calls.Load() != 2 {
				t.Fatal("text retried, followed a redirect or leaked error details")
			}
		})
	}
}

func TestHealthProbeTransportBounds(t *testing.T) {
	s := newProbeTransportServer(t)
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		if req.Method == http.MethodGet {
			io.WriteString(w, adapterFixtures[ProtocolOpenAI].catalog+strings.Repeat(" ", healthProbeCatalogBytes))
			return
		}
		io.WriteString(w, strings.Repeat(" ", healthProbeTextBytes+1))
	}))
	defer up.Close()
	route := probeTransportRoute(ProtocolOpenAI, up.URL)
	p := Provider{Protocol: ProtocolOpenAI, BaseURL: up.URL, APIKey: contractCredential}
	if names, result := s.probeCatalog(t.Context(), p); names != nil || result.Status != "too_large" {
		t.Fatal("accepted oversized catalog")
	}
	for _, stream := range []bool{false, true} {
		if result := s.probeText(t.Context(), route, stream); result.Status != "too_large" {
			t.Fatalf("unexpected oversize status %s", result.Status)
		}
	}
	s.gateway.setAllowPrivate(false)
	if result := s.probeText(t.Context(), route, false); result.Status != "network_error" {
		t.Fatal("probe bypassed gateway private-address policy")
	}
	s.gateway.setAllowPrivate(true)
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	if result := s.probeText(ctx, route, true); result.Status != "timeout" {
		t.Fatal("expired probe did not time out")
	}
	route.Capabilities.OutputText = CapabilityUnsupported
	if result := s.probeText(t.Context(), route, false); result.Status != "unsupported" {
		t.Fatal("non-text route was eligible")
	}
	p.APIKey = ""
	if _, result := s.probeCatalog(t.Context(), p); result.Status != "invalid" || calls.Load() != 3 {
		t.Fatal("an ineligible request reached the upstream")
	}
}

func TestHealthProbeTransportNoHTTP2(t *testing.T) {
	s := newProbeTransportServer(t)
	up := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.ProtoMajor != 1 || !req.Close {
			t.Error("probe permitted multiplexing or connection reuse")
		}
		io.WriteString(w, adapterFixtures[ProtocolOpenAI].noUsage)
	}))
	up.EnableHTTP2 = true
	up.TLS = &tls.Config{NextProtos: []string{"h2", "http/1.1"}}
	up.StartTLS()
	defer up.Close()
	base := s.gateway.httpClient(healthProbeConnect).Transport.(*http.Transport)
	base.TLSClientConfig = up.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	result := s.probeText(t.Context(), probeTransportRoute(ProtocolOpenAI, up.URL), false)
	if result.Status != "ok" || result.Tokens != 0 || result.CostNano != nil || base.DisableKeepAlives || !base.ForceAttemptHTTP2 {
		t.Fatal("invalid synthetic usage or shared transport modified")
	}
}

func TestHealthProbeTransportUsageBounds(t *testing.T) {
	route := probeTransportRoute(ProtocolOpenAI, "")
	route.InputPriceNano = int64ptr(maxPriceNano)
	for _, usage := range []Usage{
		{Quality: "estimated", InputTokens: int64ptr(4), OutputTokens: int64ptr(2)},
		{Quality: "real", InputTokens: int64ptr(4)},
		{Quality: "real", InputTokens: int64ptr(-1), OutputTokens: int64ptr(2)},
		{Quality: "real", InputTokens: int64ptr(maxModelTokenLimit), OutputTokens: int64ptr(2)},
	} {
		var result healthProbeResult
		result.recordProbeUsage(route, usage)
		if result.Tokens != 0 || result.CostNano != nil {
			t.Fatal("priced incomplete, estimated or out-of-range usage")
		}
	}
}

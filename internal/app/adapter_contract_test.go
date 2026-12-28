package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// The fixtures describe the same conversation on each native wire. Keep them
// independent of the production encoders, including the translated SSE chunks.
type adapterFixture struct {
	authHeader, authValue                      string
	catalogPath, catalog, chatPath, streamPath string
	completion, noUsage, stream, interrupted   string
}

const contractCredential = "synthetic-adapter-value"

var adapterFixtures = map[string]adapterFixture{
	ProtocolOpenAI: {
		authHeader: "Authorization", authValue: "Bearer " + contractCredential,
		catalogPath: "/models", catalog: `{"data":[{"id":"native-model"}]}`,
		chatPath: "/chat/completions", streamPath: "/chat/completions",
		completion: `{"model":"native-model","choices":[{"index":0,"message":{"role":"assistant","content":"answer","tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"n\":7}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":13,"completion_tokens":5}}`,
		noUsage:    `{"choices":[{"index":0,"message":{"role":"assistant","content":"answer"},"finish_reason":"stop"}]}`,
		stream: diagnosticSSE(
			`{"model":"native-model","choices":[{"index":0,"delta":{"role":"assistant","content":"answer"}}]}`,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"n\":"}}]}}]}`,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"7}"}}]},"finish_reason":"tool_calls"}]}`,
			`{"choices":[],"usage":{"prompt_tokens":13,"completion_tokens":5}}`, "[DONE]"),
		interrupted: diagnosticSSE(`{"choices":[{"index":0,"delta":{"content":"partial"}}]}`),
	},
	ProtocolAnthropic: {
		authHeader: "X-Api-Key", authValue: contractCredential,
		catalogPath: "/v1/models", catalog: `{"data":[{"id":"native-model"}],"has_more":false}`,
		chatPath: "/v1/messages", streamPath: "/v1/messages",
		completion: `{"type":"message","id":"m","content":[{"type":"text","text":"answer"},{"type":"tool_use","id":"call_1","name":"lookup","input":{"n":7}}],"stop_reason":"tool_use","usage":{"input_tokens":11,"cache_read_input_tokens":2,"output_tokens":5}}`,
		noUsage:    `{"type":"message","id":"m","content":[{"type":"text","text":"answer"}],"stop_reason":"end_turn"}`,
		stream: diagnosticSSE(
			`{"type":"message_start","message":{"id":"m","usage":{"input_tokens":11,"cache_read_input_tokens":2}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"answer"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"call_1","name":"lookup","input":{}}}`,
			`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"n\":"}}`,
			`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"7}"}}`,
			`{"type":"content_block_stop","index":1}`,
			`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":5}}`,
			`{"type":"message_stop"}`),
		interrupted: diagnosticSSE(`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"partial"}}`),
	},
	ProtocolGemini: {
		authHeader: "X-Goog-Api-Key", authValue: contractCredential,
		catalogPath: "/v1beta/models", catalog: `{"models":[{"name":"models/native-model","supportedGenerationMethods":["generateContent"]}]}`,
		chatPath: "/v1beta/models/native-model:generateContent", streamPath: "/v1beta/models/native-model:streamGenerateContent?alt=sse",
		completion: `{"candidates":[{"index":0,"content":{"parts":[{"text":"answer"},{"functionCall":{"id":"call_1","name":"lookup","args":{"n":7}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":13,"candidatesTokenCount":4,"thoughtsTokenCount":1}}`,
		noUsage:    `{"candidates":[{"content":{"parts":[{"text":"answer"}]},"finishReason":"STOP"}]}`,
		stream: diagnosticSSE(
			`{"candidates":[{"index":0,"content":{"parts":[{"text":"answer"}]}}]}`,
			`{"candidates":[{"index":0,"content":{"parts":[{"functionCall":{"id":"call_1","name":"lookup","args":{"n":7}}}]},"finishReason":"STOP"}]}`,
			`{"usageMetadata":{"promptTokenCount":13,"candidatesTokenCount":4,"thoughtsTokenCount":1}}`),
		interrupted: diagnosticSSE(`{"candidates":[{"index":0,"content":{"parts":[{"text":"partial"}]}}]}`),
	},
}

func TestBuiltinAdapterContract(t *testing.T) {
	registry := NewBuiltinAdapterRegistry()
	names := builtinProtocolNames()
	if len(names) == 0 || len(names) != len(registry.adapters) || len(names) != len(adapterFixtures) {
		t.Fatalf("registry, probe and fixture lists differ: %v", names)
	}
	for i, name := range names {
		t.Run(name, func(t *testing.T) {
			a, err := registry.Get(name)
			f, ok := adapterFixtures[name]
			if err != nil || !ok || name == "" || a.Protocol() != name || builtinProtocols[i].newAdapter().Protocol() != name || !isBuiltinProtocol(name) {
				t.Fatalf("missing or mismatched registration/fixture for %q: %v", name, err)
			}
			if err := validateProviderInput(ProviderInput{Name: "test", Protocol: " " + strings.ToUpper(name) + " ", BaseURL: "https://adapter.invalid"}); err != nil {
				t.Fatal(err)
			}
			route := Route{ProviderProtocol: name, ProviderAPIKey: contractCredential, ProviderBaseURL: "https://adapter.invalid", UpstreamModel: "native-model"}
			t.Run("catalog", func(t *testing.T) { f.checkCatalog(t, a, route) })
			for _, stream := range []bool{false, true} {
				mode := "json"
				fields := ""
				if stream {
					mode = "sse"
					fields = `"stream":true,"stream_options":{"include_usage":true},`
				}
				t.Run(mode, func(t *testing.T) {
					raw := `{` + fields + `"model":"client-model","messages":[{"role":"user","content":"query"}],"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object","properties":{"n":{"type":"integer"}}}}}]}`
					in := auditRequest(t, raw)
					f.checkRequest(t, a, route, in)
					if stream {
						f.checkStream(t, a, route, in)
					} else {
						f.checkCompletion(t, a, route, in)
					}
					if !reflect.DeepEqual(in, auditRequest(t, raw)) {
						t.Fatal("adapter mutated request data shared with subsequent routes")
					}
				})
			}
			t.Run("errors", func(t *testing.T) { f.checkErrors(t, a, route) })
		})
	}
}

func (f adapterFixture) checkAuth(t *testing.T, req *http.Request) {
	t.Helper()
	if req.URL.Host != "adapter.invalid" || strings.Contains(req.URL.String(), contractCredential) || req.Header.Get(f.authHeader) != f.authValue {
		t.Fatal("incorrect authentication or credential in endpoint")
	}
	for _, key := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key"} {
		if key != f.authHeader && req.Header.Get(key) != "" {
			t.Fatalf("unexpected authentication header %s", key)
		}
	}
}

type contractTransport func(*http.Request) (*http.Response, error)

func (rt contractTransport) RoundTrip(req *http.Request) (*http.Response, error) { return rt(req) }

func (f adapterFixture) checkCatalog(t *testing.T, a Adapter, route Route) {
	p := Provider{Protocol: a.Protocol(), BaseURL: route.ProviderBaseURL, APIKey: route.ProviderAPIKey}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client := &http.Client{Transport: contractTransport(func(req *http.Request) (*http.Response, error) {
		f.checkAuth(t, req)
		if req.Method != http.MethodGet || req.URL.Path != f.catalogPath {
			t.Fatalf("unexpected discovery request %s %s", req.Method, req.URL.Path)
		}
		if ctx.Err() != nil && req.Context().Err() == nil {
			t.Fatal("discovery lost cancellation")
		}
		if err := req.Context().Err(); err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(f.catalog))}, nil
	})}
	result, err := a.Discover(ctx, p, client)
	if err != nil || !result.Authoritative || len(result.Models) != 1 || result.Models[0].ID != route.UpstreamModel {
		t.Fatalf("catalog=%+v err=%v", result, err)
	}
	if debug, err := json.Marshal(result.Debug); err != nil || strings.Contains(string(debug), contractCredential) {
		t.Fatal("catalog diagnostics exposed authentication data")
	}
	cancel()
	if _, err := a.Discover(ctx, p, client); err == nil {
		t.Fatal("canceled discovery succeeded")
	}
}

func (f adapterFixture) checkRequest(t *testing.T, a Adapter, route Route, in ChatRequest) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, changes, err := a.BuildChatRequest(ctx, route, in)
	if err != nil {
		t.Fatal(err)
	}
	defer req.Body.Close()
	f.checkAuth(t, req)
	path, accept := f.chatPath, "application/json"
	if in.Stream {
		path, accept = f.streamPath, "text/event-stream"
	}
	if req.Method != http.MethodPost || req.URL.RequestURI() != path || req.Header.Get("Accept") != accept || req.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("unexpected request %s %s", req.Method, req.URL.RequestURI())
	}
	body, err := io.ReadAll(req.Body)
	if err != nil || !json.Valid(body) {
		t.Fatalf("invalid request body: %v", err)
	}
	wire := string(body)
	if strings.Contains(wire+strings.Join(changes, ""), contractCredential) || strings.Contains(wire, in.Model) || !strings.Contains(wire, `"query"`) || !strings.Contains(wire, `"lookup"`) {
		t.Fatal("lost input, leaked authentication data, or sent the client model upstream")
	}
	if !strings.Contains(path, route.UpstreamModel) {
		var envelope struct {
			Model  string
			Stream *bool
		}
		if json.Unmarshal(body, &envelope) != nil || envelope.Model != route.UpstreamModel || envelope.Stream == nil || *envelope.Stream != in.Stream {
			t.Fatalf("incorrect upstream model or stream flag: %s", wire)
		}
	}
	if req.Context().Err() != nil {
		t.Fatal("request canceled before dispatch")
	}
	cancel()
	if !errors.Is(req.Context().Err(), context.Canceled) {
		t.Fatal("request lost caller cancellation")
	}
}

type contractOutput struct {
	role, text, id, kind, name, arguments, finish string
	prompt, completion                            int
}

func (out *contractOutput) observe(t *testing.T, data []byte, stream bool) {
	t.Helper()
	var event struct {
		Model   string
		Choices []struct {
			Index          *int
			Message, Delta struct {
				Role, Content string
				Tools         []struct {
					Index    *int
					ID, Type string
					Function struct{ Name, Arguments string }
				} `json:"tool_calls"`
			}
			Finish string `json:"finish_reason"`
		}
		Usage *struct {
			Prompt     int `json:"prompt_tokens"`
			Completion int `json:"completion_tokens"`
		}
	}
	if err := json.Unmarshal(data, &event); err != nil || event.Model != "client-model" || len(event.Choices) > 1 || (len(event.Choices) == 0 && event.Usage == nil) {
		t.Fatalf("invalid downstream event: %s (%v)", data, err)
	}
	for _, choice := range event.Choices {
		if choice.Index == nil || *choice.Index != 0 {
			t.Fatalf("wrong choice index: %s", data)
		}
		msg := choice.Message
		if stream {
			msg = choice.Delta
		}
		out.role += msg.Role
		out.text += msg.Content
		out.finish += choice.Finish
		for _, tool := range msg.Tools {
			if stream && (tool.Index == nil || *tool.Index != 0) {
				t.Fatalf("wrong tool index: %s", data)
			}
			out.id += tool.ID
			out.kind += tool.Type
			out.name += tool.Function.Name
			out.arguments += tool.Function.Arguments
		}
	}
	if event.Usage != nil {
		out.prompt, out.completion = event.Usage.Prompt, event.Usage.Completion
	}
}

func (out contractOutput) check(t *testing.T, u Usage, text string) {
	t.Helper()
	want := contractOutput{"assistant", "answer", "call_1", "function", "lookup", `{"n":7}`, "tool_calls", 13, 5}
	if out != want || text != out.text || u.Quality != "real" || value64(u.InputTokens) != 13 || value64(u.OutputTokens) != 5 {
		t.Fatalf("unexpected output=%+v text=%q usage=%+v", out, text, u)
	}
}

func (f adapterFixture) checkCompletion(t *testing.T, a Adapter, route Route, in ChatRequest) {
	raw := []byte(f.completion)
	data, u, text, err := a.DecodeChatResponse(route, in, raw)
	if err != nil || string(raw) != f.completion {
		t.Fatalf("decode failed or altered response buffer: %v", err)
	}
	var out contractOutput
	out.observe(t, data, false)
	out.check(t, u, text)
	data, u, text, err = a.DecodeChatResponse(route, in, []byte(f.noUsage))
	if err != nil || u.Quality != "estimated" || value64(u.InputTokens) == 0 || value64(u.OutputTokens) == 0 || text != "answer" {
		t.Fatalf("missing usage estimate: usage=%+v err=%v", u, err)
	}
	var basic contractOutput
	basic.observe(t, data, false)
	if basic.finish != "stop" || basic.text != text {
		t.Fatalf("unexpected completion: %+v", basic)
	}
}

func (f adapterFixture) checkStream(t *testing.T, a Adapter, route Route, in ChatRequest) {
	decoder := a.NewStreamDecoder(route, in, strings.NewReader(f.stream))
	progress := 0
	reporter, ok := decoder.(StreamProgressReporter)
	if !ok {
		t.Fatal("missing progress reporter")
	}
	reporter.SetProgressCallback(func() { progress++ })
	var out contractOutput
	var text string
	var usage Usage
	var committed bool
	for range 32 {
		data, delta, u, valid, done, err := decoder.Next()
		if err != nil {
			t.Fatal(err)
		}
		if len(data) > 0 {
			if !committed && !valid {
				t.Fatal("first output cannot select the route")
			}
			out.observe(t, data, true)
		}
		committed = committed || valid
		text += delta
		if u != nil {
			usage = *u
		}
		if done {
			ev := decoderEvidence(t, decoder)
			if !committed || progress == 0 || !ev.UsageReceived || !ev.TerminalReceived || !ev.AllChoicesFinished || ev.ExpectedChoices != 1 {
				t.Fatalf("missing progress or completion: progress=%d evidence=%+v", progress, ev)
			}
			out.check(t, usage, text)
			return
		}
	}
	t.Fatal("decoder did not terminate")
}

func (f adapterFixture) checkErrors(t *testing.T, a Adapter, route Route) {
	const failure = `{"type":"error","error":{"code":429,"message":"private detail ` + contractCredential + `"}}`
	in := ChatRequest{Model: "client-model"}
	for _, malformed := range []bool{false, true} {
		body := failure
		if malformed {
			body = "{"
		}
		for _, stream := range []bool{false, true} {
			in.Stream = stream
			var data []byte
			var err error
			if stream {
				decoder := a.NewStreamDecoder(route, in, strings.NewReader(diagnosticSSE(body)))
				var valid, done bool
				data, _, _, valid, done, err = decoder.Next()
				if valid || done || decoderEvidence(t, decoder).TerminalReceived {
					t.Fatal("error event accepted as output or terminal")
				}
			} else {
				data, _, _, err = a.DecodeChatResponse(route, in, []byte(body))
			}
			if err == nil || len(data) != 0 || strings.Contains(err.Error(), contractCredential) || strings.Contains(err.Error(), "private detail") {
				t.Fatalf("error swallowed or exposed to caller (stream=%v)", stream)
			}
			if malformed {
				var pe *protocolDiagnosticError
				if !errors.As(err, &pe) || pe.code != "upstream_invalid_json" {
					t.Fatalf("unexpected malformed event error: %v", err)
				}
			} else {
				var pe *providerStreamError
				if !errors.As(err, &pe) || pe.code != "429" || pe.protocol != a.Protocol() || pe.nonstream == stream || strings.Contains(pe.message, contractCredential) {
					t.Fatalf("incorrect provider error classification: %v", err)
				}
			}
		}
	}
	decoder := a.NewStreamDecoder(route, in, strings.NewReader(f.interrupted))
	if _, text, _, valid, done, err := decoder.Next(); err != nil || !valid || done || text != "partial" {
		t.Fatalf("missing partial answer: %v", err)
	}
	_, _, _, valid, done, err := decoder.Next()
	var pe *protocolDiagnosticError
	if done || valid || !errors.As(err, &pe) || !slices.Contains([]string{"upstream_incomplete_response", "upstream_missing_terminal"}, pe.code) || decoderEvidence(t, decoder).TerminalReceived {
		t.Fatalf("truncation not reported: valid=%v done=%v err=%v", valid, done, err)
	}
}

func TestBuiltinRegistryContract(t *testing.T) {
	names := builtinProtocolNames()
	if !slices.Equal(names, []string{ProtocolOpenAI, ProtocolAnthropic, ProtocolGemini}) {
		t.Fatalf("probe order=%q", names)
	}
	names[0] = "changed"
	if builtinProtocolNames()[0] != ProtocolOpenAI {
		t.Fatal("caller modified shared probe order")
	}
	const unknown = "external"
	if _, err := NewBuiltinAdapterRegistry().Get(unknown); err == nil || isBuiltinProtocol(unknown) || validateProviderInput(ProviderInput{Name: "test", Protocol: unknown, BaseURL: "https://adapter.invalid"}) == nil {
		t.Fatal("unsupported protocol accepted")
	}
	// Reject each catalog in turn to exercise the entire automatic probe order.
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
	defer up.Close()
	s := testServer(t, testStore(t))
	defer s.gateway.CloseUpstreams()
	for _, registry := range []*AdapterRegistry{NewBuiltinAdapterRegistry(), NewAdapterRegistry(NewGeminiAdapter(), NewOpenAIAdapter())} {
		s.adapters = registry
		w := httptest.NewRecorder()
		s.adminProbe(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"protocol":"auto","base_url":"`+up.URL+`"}`)))
		var response struct{ Attempts []struct{ Protocol string } }
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != http.StatusOK {
			t.Fatalf("probe failed: %d %s", w.Code, w.Body)
		}
		var got, want []string
		for _, attempt := range response.Attempts {
			got = append(got, attempt.Protocol)
		}
		for _, protocol := range builtinProtocolNames() {
			if _, err := registry.Get(protocol); err == nil {
				want = append(want, protocol)
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("probed %v, want %v", got, want)
		}
	}
}

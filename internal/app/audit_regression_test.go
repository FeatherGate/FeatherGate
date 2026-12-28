package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func auditRequest(t *testing.T, raw string) ChatRequest {
	t.Helper()
	r, e := ValidateChatRequest([]byte(raw))
	if e != nil {
		t.Fatal(e)
	}
	return r
}

func TestAuditDeveloperRoleCompatibility(t *testing.T) {
	_, e := ValidateChatRequest([]byte(`{"model":"m","messages":[{"role":"developer","content":"Follow the schema"},{"role":"user","content":"hi"}]}`))
	if e != nil {
		t.Fatalf("valid Chat Completions developer role rejected: %v", e)
	}
}

func TestAuditOpenAIPreservesMessageReasoning(t *testing.T) {
	r := auditRequest(t, `{"model":"m","messages":[{"role":"user","content":"weather"},{"role":"assistant","content":null,"reasoning_content":"Need the weather tool","tool_calls":[{"id":"call_1","type":"function","function":{"name":"weather","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_1","content":"sunny"}]}`)
	out, changes, e := NewOpenAIAdapter().BuildChatRequest(context.Background(), Route{UpstreamModel: "deepseek-reasoner"}, r)
	if e != nil {
		t.Fatal(e)
	}
	b, _ := io.ReadAll(out.Body)
	if !strings.Contains(string(b), `"reasoning_content":"Need the weather tool"`) {
		t.Fatalf("message reasoning dropped without warning; changes=%v body=%s", changes, b)
	}
}

func TestAuditStructuredOutputNotSilentlyDropped(t *testing.T) {
	r := auditRequest(t, `{"model":"m","messages":[{"role":"user","content":"Return a person"}],"response_format":{"type":"json_schema","json_schema":{"name":"person","strict":true,"schema":{"type":"object","properties":{"name":{"type":"string"}},"required":["name"],"additionalProperties":false}}}}`)
	for _, a := range []Adapter{NewAnthropicAdapter(), NewGeminiAdapter()} {
		t.Run(a.Protocol(), func(t *testing.T) {
			out, changes, e := a.BuildChatRequest(context.Background(), Route{UpstreamModel: "model"}, r)
			if e != nil {
				return
			}
			b, _ := io.ReadAll(out.Body)
			if !strings.Contains(string(b), `"person"`) {
				t.Fatalf("structured-output constraint accepted but omitted from upstream; changes=%v body=%s", changes, b)
			}
		})
	}
}

func TestAuditGeminiVisibleSignedText(t *testing.T) {
	body := []byte(`{"responseId":"r","candidates":[{"index":0,"content":{"parts":[{"text":"Visible final answer","thoughtSignature":"opaque-signature"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":4}}`)
	out, _, txt, e := NewGeminiAdapter().DecodeChatResponse(Route{}, ChatRequest{Model: "m"}, body)
	if e != nil {
		t.Fatal(e)
	}
	if txt != "Visible final answer" {
		t.Fatalf("visible text discarded because it carries thoughtSignature; text=%q response=%s", txt, out)
	}
}

func TestAuditGeminiToolIndexesAcrossEvents(t *testing.T) {
	events := []string{
		`{"candidates":[{"index":0,"content":{"parts":[{"functionCall":{"id":"a","name":"alpha","args":{"x":1}}}]}}]}`,
		`{"candidates":[{"index":0,"content":{"parts":[{"functionCall":{"id":"b","name":"beta","args":{"y":2}}}]}}]}`,
	}
	var stream string
	for _, v := range events {
		stream += "data: " + v + "\n\n"
	}
	d := NewGeminiAdapter().NewStreamDecoder(Route{}, ChatRequest{Model: "m"}, strings.NewReader(stream))
	for want := 0; want < 2; want++ {
		b, _, _, _, _, e := d.Next()
		if e != nil {
			t.Fatal(e)
		}
		var obj struct {
			Choices []struct {
				Delta struct {
					Tools []struct {
						Index int `json:"index"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		json.Unmarshal(b, &obj)
		got := obj.Choices[0].Delta.Tools[0].Index
		if got != want {
			t.Fatalf("separate tool call got index %d, want %d; second event=%s", got, want, b)
		}
	}
}

func TestAuditGeminiToolFinishRetainsHistory(t *testing.T) {
	stream := "data: " + `{"candidates":[{"index":0,"content":{"parts":[{"functionCall":{"id":"a","name":"alpha","args":{}}}]}}]}` + "\n\ndata: " + `{"candidates":[{"index":0,"finishReason":"STOP"}]}` + "\n\n"
	d := NewGeminiAdapter().NewStreamDecoder(Route{}, ChatRequest{Model: "m"}, strings.NewReader(stream))
	d.Next()
	b, _, _, _, _, e := d.Next()
	if e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(string(b), `"finish_reason":"tool_calls"`) {
		t.Fatalf("separate final event loses tool-call finish reason: %s", b)
	}
}

func TestAuditGeminiTruncatedStreamMustFail(t *testing.T) {
	stream := "data: " + `{"candidates":[{"index":0,"content":{"parts":[{"text":"partial answer"}]}}]}` + "\n\n"
	d := NewGeminiAdapter().NewStreamDecoder(Route{}, ChatRequest{Model: "m"}, strings.NewReader(stream))
	d.Next()
	_, _, _, _, done, e := d.Next()
	if e == nil && done {
		t.Fatal("EOF without any finishReason accepted as successful completion")
	}
}

func TestAuditConfigImportCreatesNewRoute(t *testing.T) {
	store := testStore(t)
	server := testServer(t, store)
	doc := configDocument{Version: 1, Providers: []configProvider{{Name: "imported", Protocol: ProtocolOpenAI, BaseURL: "https://example.com/v1"}}, Routes: []configRoute{{ProviderName: "imported", UpstreamModel: "m", Input: RouteInput{Alias: "imported-route", Enabled: true, PublicVisible: true, CostType: "free"}}}}
	body, _ := json.Marshal(map[string]any{"revision": mustPreviewRevision(t, server, doc), "config": doc})
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/admin/api/config/import/apply", strings.NewReader(string(body)))
	server.adminConfigImportApply(w, r)
	routes, _ := store.ListRoutes(context.Background(), false)
	providers, _ := store.ListProviders(context.Background())
	if w.Code != 200 || len(routes) != 1 {
		t.Fatalf("clean import status=%d routes=%d providers-already-written=%d body=%s", w.Code, len(routes), len(providers), w.Body.String())
	}
}

func TestAuditMultimodalHTTPErrorNotRetriedAfterOtherTransportFailure(t *testing.T) {
	calls := 0
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path == "/bad/chat/completions" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: invalid-json\n\n")
	}))
	defer up.Close()
	store := testStore(t)
	s := testServer(t, store)
	req := auditRequest(t, `{"model":"m","stream":true,"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,`+testPNGBase64+`"}}]}]}`)
	base := Route{UpstreamModel: "m", ProviderProtocol: ProtocolOpenAI, ProviderAPIKey: "mock", ProviderStatus: "ready", Enabled: true, Available: true, Capabilities: Capabilities{InputImage: CapabilitySupported, OutputText: CapabilitySupported}}
	first := base
	first.ID = 1
	first.ProviderBaseURL = up.URL + "/bad"
	second := base
	second.ID = 2
	second.ProviderBaseURL = up.URL + "/framing"
	_, _, _, _, attempts, _ := s.gateway.ExecuteStream(context.Background(), httptest.NewRecorder(), req, []Route{first, second})
	if calls != 2 {
		t.Fatalf("mixed HTTP/transport failures retried explicit HTTP-error route; calls=%d attempts=%+v", calls, attempts)
	}
}

func TestAuditGlobalFirstTokenTimeout(t *testing.T) {
	store := testStore(t)
	s := testServer(t, store)
	if e := store.PutSetting(context.Background(), "timeouts", map[string]int{"connect": 2, "first_token": 7, "total": 31}); e != nil {
		t.Fatal(e)
	}
	got := s.gateway.routeTimeouts(context.Background(), Route{})
	if got.FailoverAfter.Seconds() != 7 || got.MaxDuration != 0 {
		t.Fatalf("saved first_token=7 seconds, effective value=%s (connect=%s max_duration=%s)", got.FailoverAfter, got.Connect, got.MaxDuration)
	}
}

type auditCountingReader struct {
	r io.Reader
	n int
}

func (r *auditCountingReader) Read(p []byte) (int, error) { n, e := r.r.Read(p); r.n += n; return n, e }
func TestAuditSSELimitAppliesBeforeUnboundedRead(t *testing.T) {
	r := &auditCountingReader{r: strings.NewReader("data: " + strings.Repeat("x", 4<<20))}
	_, _, e := NewSSEReader(r).Next()
	if e == nil {
		t.Fatal("expected oversized event rejection")
	}
	if r.n > maxSSEEventBytes+(64<<10) {
		t.Fatalf("max event=%d but reader consumed/allocated entire %d-byte newline-free line before rejecting", maxSSEEventBytes, r.n)
	}
}

func TestAuditConfigImportValidatesTimeouts(t *testing.T) {
	store := testStore(t)
	s := testServer(t, store)
	doc := configDocument{Version: 1, Settings: settingsDocument{Timeouts: map[string]int{"connect": 0, "first_token": 0, "total": 0}}}
	rev := bindInvalidImport(t, mustConfigRevision(t, store), doc, s.gateway.allowPrivate())
	body, _ := json.Marshal(map[string]any{"revision": rev, "config": doc})
	w := httptest.NewRecorder()
	s.adminConfigImportApply(w, httptest.NewRequest(http.MethodPost, "/admin/api/config/import/apply", strings.NewReader(string(body))))
	requireImportError(t, w, http.StatusBadRequest, "invalid_config")
}

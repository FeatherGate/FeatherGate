package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

const decisionsTestEndpoint = "/v1/decisions"

func decisionsTestRoute(t *testing.T, store *Store, name, protocol, model string) Route {
	t.Helper()
	ctx := context.Background()
	provider, err := store.CreateProvider(ctx, ProviderInput{Name: name, Protocol: protocol, BaseURL: "https://" + name + ".example/v1", APIKey: "synthetic-" + name + "-credential"})
	if err != nil {
		t.Fatal(err)
	}
	upstream, err := store.AddManualModel(ctx, provider.ID, model)
	if err != nil {
		t.Fatal(err)
	}
	route, err := store.CreateRoute(ctx, RouteInput{ProviderModelID: upstream.ID, Alias: "alias-" + name, Enabled: true, PublicVisible: true, CostType: "free", Capabilities: Capabilities{Chat: CapabilityUnsupported}})
	if err != nil {
		t.Fatal(err)
	}
	return route
}

func decisionsTestRequest(token, contentType string, body []byte) *http.Request {
	req := httptest.NewRequest(http.MethodPost, decisionsTestEndpoint, bytes.NewReader(body))
	req.Host = "api.example.invalid"
	req.RemoteAddr = "127.0.0.1:32123"
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	return req
}

func decisionsTestSend(server *Server, req *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	server.Handler().ServeHTTP(w, req)
	return w
}

func decisionsTestDecodeJSON(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var doc map[string]any
	if err := decoder.Decode(&doc); err != nil {
		t.Fatalf("invalid JSON %q: %v", string(raw), err)
	}
	return doc
}

func decisionsTestRequireError(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	nativeHandlerRequireStatus(t, response, status)
	var envelope struct {
		Error struct {
			Type string `json:"type"`
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("invalid error envelope: %s: %v", response.Body.String(), err)
	}
	if code != "" && envelope.Error.Code != code {
		t.Fatalf("error code=%q want=%q body=%s", envelope.Error.Code, code, response.Body.String())
	}
}

func TestDecisionsPassthroughRewritesOnlyModel(t *testing.T) {
	for _, fixture := range []struct {
		name, contentType, response string
		status                      int
	}{
		{
			name:        "standard",
			contentType: "application/json",
			response:    `{"model":"gpt-6-luna","answers":[{"name":"is_spam","value":false,"confidence":0.98},{"name":"topic","value":"tech"}],"usage":{"input_tokens":120,"input_tokens_details":{"cached_tokens":40,"cache_write_tokens":10},"output_tokens":0,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":120},"future":{"opaque":[true,null,9007199254740993]}}`,
			status:      200,
		},
		{
			name:        "charset and 201",
			contentType: "application/json; charset=utf-8",
			response:    `{"model":"gpt-6-luna","answers":[{"value":4}],"usage":{"input_tokens":10,"output_tokens":0,"total_tokens":10}}`,
			status:      201,
		},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			store := testStore(t)
			route := decisionsTestRoute(t, store, "passthrough", ProtocolOpenAI, "gpt-6-luna")
			token := nativeHandlerKey(t, store, "decisions-passthrough", KeyInput{})
			server := testServer(t, store)
			payload := `{"model":"` + route.Alias + `","input":[{"role":"user","content":[{"type":"input_text","text":"Check this page"},{"type":"input_image","image_url":"data:image/png;base64,iVBORw0KGgo="},{"type":"input_json","json":{"id":9007199254740993,"active":true,"note":null}}]}],"questions":[{"type":"predicate","name":"is_spam","instructions":"Is this spam?"},{"type":"choice","name":"topic","instructions":"Pick a topic","choices":["tech","news"]},{"type":"score","name":"quality","instructions":"Rate quality","levels":5}],"prompt_cache_key":"ext-v1","prompt_cache_options":{"retention":"24h"},"safety_identifier":"user_42","future_option":{"keep":[true,null,0.25,9007199254740993]}}`
			calls := 0
			var sent []byte
			nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != http.MethodPost || r.URL.Path != decisionsTestEndpoint {
					t.Fatalf("upstream request=%s %s", r.Method, r.URL)
				}
				if r.Header.Get("Authorization") != "Bearer synthetic-passthrough-credential" {
					t.Fatal("provider credential was not selected")
				}
				if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
					t.Fatalf("upstream content-type=%q", r.Header.Get("Content-Type"))
				}
				var err error
				sent, err = io.ReadAll(r.Body)
				if err != nil {
					t.Fatal(err)
				}
				return &http.Response{
					StatusCode: fixture.status,
					Header:     http.Header{"Content-Type": {fixture.contentType}},
					Body:       io.NopCloser(strings.NewReader(fixture.response)),
					Request:    r,
				}, nil
			})
			w := decisionsTestSend(server, decisionsTestRequest(token, "application/json; charset=utf-8", []byte(payload)))
			nativeHandlerRequireStatus(t, w, fixture.status)
			if calls != 1 || w.Header().Get("Content-Type") != fixture.contentType || w.Body.String() != fixture.response {
				t.Fatalf("opaque response changed: calls=%d content-type=%q body=%q", calls, w.Header().Get("Content-Type"), w.Body.String())
			}
			got := decisionsTestDecodeJSON(t, sent)
			want := decisionsTestDecodeJSON(t, []byte(payload))
			want["model"] = route.UpstreamModel
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("upstream payload changed:\ngot=%#v\nwant=%#v", got, want)
			}
			if !bytes.Contains(sent, []byte("9007199254740993")) {
				t.Fatalf("large integer precision lost in upstream body: %s", string(sent))
			}
			item := telemetryLog(t, store, decisionsTestEndpoint, w.Header().Get("X-Request-ID"))
			if item["delivery_mode"] != "nonstream" || item["endpoint"] != decisionsTestEndpoint || item["http_status"] != fixture.status {
				t.Fatalf("unexpected telemetry log: %#v", item)
			}
		})
	}
}

func TestDecisionsValidationAndACL(t *testing.T) {
	store := testStore(t)
	route := decisionsTestRoute(t, store, "validation", ProtocolOpenAI, "gpt-6-luna")
	token := nativeHandlerKey(t, store, "decisions-validation", KeyInput{})
	denied := nativeHandlerKey(t, store, "decisions-denied", KeyInput{PermissionMode: "selected", AllowedModels: []string{"some-other-model"}})
	server := testServer(t, store)
	nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
		t.Fatalf("invalid or denied request reached upstream: %s", r.URL)
		return nil, nil
	})
	for _, fixture := range []struct {
		name, token, contentType, body string
		status                         int
		code                           string
	}{
		{"missing auth", "", "application/json", `{"model":"` + route.Alias + `","input":"hi","questions":[{"type":"predicate","instructions":"ok?"}]}`, 401, "invalid_api_key"},
		{"wrong content type text", token, "text/plain", `{"model":"` + route.Alias + `","input":"hi","questions":[{"type":"predicate","instructions":"ok?"}]}`, http.StatusUnsupportedMediaType, "unsupported_media_type"},
		{"wrong content type multipart", token, "multipart/form-data; boundary=abc", `--abc--`, http.StatusUnsupportedMediaType, "unsupported_media_type"},
		{"invalid json", token, "application/json", `{bad`, 400, "invalid_json"},
		{"missing model", token, "application/json", `{"input":"hi","questions":[{"type":"predicate","instructions":"ok?"}]}`, 400, "missing_model"},
		{"blank model", token, "application/json", `{"model":"   ","input":"hi","questions":[{"type":"predicate","instructions":"ok?"}]}`, 400, "missing_model"},
		{"missing questions", token, "application/json", `{"model":"` + route.Alias + `","input":"hi"}`, 400, "missing_questions"},
		{"empty questions", token, "application/json", `{"model":"` + route.Alias + `","input":"hi","questions":[]}`, 400, "missing_questions"},
		{"missing input", token, "application/json", `{"model":"` + route.Alias + `","questions":[{"type":"predicate","instructions":"ok?"}]}`, 400, "missing_input"},
		{"null input", token, "application/json", `{"model":"` + route.Alias + `","input":null,"questions":[{"type":"predicate","instructions":"ok?"}]}`, 400, "missing_input"},
		{"stream unsupported", token, "application/json", `{"model":"` + route.Alias + `","input":"hi","questions":[{"type":"predicate","instructions":"ok?"}],"stream":true}`, 400, "unsupported_stream"},
		{"model ACL", denied, "application/json", `{"model":"` + route.Alias + `","input":"hi","questions":[{"type":"predicate","instructions":"ok?"}]}`, 403, "model_not_allowed"},
		{"unknown model", token, "application/json", `{"model":"nonexistent-model","input":"hi","questions":[{"type":"predicate","instructions":"ok?"}]}`, 404, "model_not_found"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			w := decisionsTestSend(server, decisionsTestRequest(fixture.token, fixture.contentType, []byte(fixture.body)))
			decisionsTestRequireError(t, w, fixture.status, fixture.code)
		})
	}
	oversized := decisionsTestRequest(token, "application/json", nil)
	oversized.ContentLength = maxPublicChatRequestBytes + 1
	decisionsTestRequireError(t, decisionsTestSend(server, oversized), http.StatusRequestEntityTooLarge, "body_too_large")
}

func TestDecisionsSkipsUnsupportedProtocols(t *testing.T) {
	for _, withOpenAI := range []bool{false, true} {
		name := "only unsupported"
		if withOpenAI {
			name = "mixed group"
		}
		t.Run(name, func(t *testing.T) {
			store := testStore(t)
			unsupported := decisionsTestRoute(t, store, "unsupported", ProtocolAnthropic, "claude-sonnet-4-5")
			routeIDs := []int64{unsupported.ID}
			if withOpenAI {
				supported := decisionsTestRoute(t, store, "supported", ProtocolOpenAI, "gpt-6-luna")
				routeIDs = append(routeIDs, supported.ID)
			}
			if _, err := store.CreateGroup(context.Background(), "decisions-mixed", routeIDs, true); err != nil {
				t.Fatal(err)
			}
			token := nativeHandlerKey(t, store, "decisions-protocol", KeyInput{})
			server := testServer(t, store)
			calls := 0
			nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.Host != "supported.example" {
					t.Fatalf("unsupported provider reached: %s", r.URL)
				}
				return nativeHandlerJSON(r, 200, `{"model":"gpt-6-luna","answers":[{"value":true}]}`), nil
			})
			body := []byte(`{"model":"decisions-mixed","input":"hello","questions":[{"type":"predicate","instructions":"is greeting?"}]}`)
			w := decisionsTestSend(server, decisionsTestRequest(token, "application/json", body))
			if withOpenAI {
				nativeHandlerRequireStatus(t, w, 200)
				if calls != 1 {
					t.Fatalf("supported calls=%d want=1", calls)
				}
			} else {
				decisionsTestRequireError(t, w, 400, "unsupported_endpoint")
				if calls != 0 {
					t.Fatalf("unsupported request forwarded: calls=%d", calls)
				}
			}
		})
	}
}

func TestDecisionsFailoverRewritesEachModel(t *testing.T) {
	store := testStore(t)
	first := decisionsTestRoute(t, store, "decisions-first", ProtocolOpenAI, "gpt-6-luna-primary")
	second := decisionsTestRoute(t, store, "decisions-second", ProtocolOpenAI, "gpt-6-luna-backup")
	if _, err := store.CreateGroup(context.Background(), "decisions-fallback", []int64{first.ID, second.ID}, true); err != nil {
		t.Fatal(err)
	}
	token := nativeHandlerKey(t, store, "decisions-fallback", KeyInput{})
	server := testServer(t, store)
	payload := `{"model":"decisions-fallback","input":"hello","questions":[{"type":"predicate","name":"q1","instructions":"ok?"}],"prompt_cache_key":"cache-1"}`
	var hosts []string
	var models []string
	nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
		hosts = append(hosts, r.URL.Host)
		sent, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		doc := decisionsTestDecodeJSON(t, sent)
		models = append(models, doc["model"].(string))
		if doc["prompt_cache_key"] != "cache-1" {
			t.Fatalf("fallback dropped fields: %#v", doc)
		}
		if len(hosts) == 1 {
			return nativeHandlerJSON(r, 500, `{"error":{"message":"temporary provider failure"}}`), nil
		}
		return nativeHandlerJSON(r, 200, `{"model":"gpt-6-luna-backup","answers":[{"name":"q1","value":true}]}`), nil
	})
	w := decisionsTestSend(server, decisionsTestRequest(token, "application/json", []byte(payload)))
	nativeHandlerRequireStatus(t, w, 200)
	if !reflect.DeepEqual(hosts, []string{"decisions-first.example", "decisions-second.example"}) {
		t.Fatalf("fallback hosts=%v", hosts)
	}
	if !reflect.DeepEqual(models, []string{"gpt-6-luna-primary", "gpt-6-luna-backup"}) {
		t.Fatalf("fallback models=%v", models)
	}
	if w.Body.String() != `{"model":"gpt-6-luna-backup","answers":[{"name":"q1","value":true}]}` {
		t.Fatalf("unexpected fallback response: %s", w.Body.String())
	}
	item := telemetryLog(t, store, decisionsTestEndpoint, w.Header().Get("X-Request-ID"))
	if item["fallback_count"] != 1 {
		t.Fatalf("fallback was not accounted: %#v", item)
	}
}

func TestDecisionsUsageCostAndRedactedSavedContent(t *testing.T) {
	store := testStore(t)
	route := decisionsTestRoute(t, store, "decisions-usage", ProtocolOpenAI, "gpt-6-luna")
	inputPrice, outputPrice := int64(2_000_000), int64(0)
	pricing := &RoutePricing{
		CachedInputPriceNano: int64ptr(500_000),
		CacheWritePriceNano:  int64ptr(2_500_000),
	}
	if _, err := store.UpdateRoute(context.Background(), route.ID, RouteInput{
		ProviderModelID: route.ProviderModelID,
		Alias:           route.Alias,
		Enabled:         true,
		PublicVisible:   true,
		CostType:        "paid",
		InputPriceNano:  &inputPrice,
		OutputPriceNano: &outputPrice,
		Pricing:         pricing,
	}); err != nil {
		t.Fatal(err)
	}
	token := nativeHandlerKey(t, store, "decisions-usage", KeyInput{SaveContent: true})
	server := testServer(t, store)
	dataURL := "data:image/png;base64,PRIVATE_BASE64_IMAGE_PAYLOAD"
	publicURL := "https://example.com/public.png"
	payload := `{"model":"` + route.Alias + `","input":[{"role":"user","content":[{"type":"input_text","text":"classify this"},{"type":"input_image","image_url":"` + dataURL + `"},{"type":"input_image","image_url":"` + publicURL + `"},{"type":"input_json","json":{"k":1}}]}],"questions":[{"type":"predicate","name":"ok","instructions":"is it ok?"}]}`
	usageJSON := `{"input_tokens":1000,"input_tokens_details":{"cached_tokens":400,"cache_write_tokens":100},"output_tokens":0,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":1000}`
	response := `{"model":"gpt-6-luna","answers":[{"name":"ok","value":true}],"usage":` + usageJSON + `}`
	nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
		sent, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(sent, []byte(dataURL)) {
			t.Fatalf("upstream did not receive original data URL image")
		}
		return nativeHandlerJSON(r, 200, response), nil
	})
	w := decisionsTestSend(server, decisionsTestRequest(token, "application/json", []byte(payload)))
	nativeHandlerRequireStatus(t, w, 200)
	if w.Body.String() != response {
		t.Fatalf("usage response changed: %s", w.Body.String())
	}
	item := telemetryLog(t, store, decisionsTestEndpoint, w.Header().Get("X-Request-ID"))
	if item["success"] != true || item["model"] != route.Alias || item["usage_quality"] != "real" {
		t.Fatalf("request metadata lost: %#v", item)
	}
	// 500 uncached * 2.0 + 400 cached * 0.5 + 100 cache_write * 2.5 = 1000 + 200 + 250 = 1450 nano USD.
	if item["input_tokens"] != int64(1000) || item["output_tokens"] != int64(0) ||
		item["cached_input_tokens"] != int64(400) || item["cache_write_tokens"] != int64(100) ||
		item["cost_nano"] != int64(1450) {
		t.Fatalf("token accounting or cost incorrect: %#v", item)
	}
	rawUsage, ok := item["usage_raw"].(json.RawMessage)
	if !ok {
		t.Fatalf("raw usage missing: %#v", item)
	}
	var gotUsage, wantUsage any
	if err := json.Unmarshal(rawUsage, &gotUsage); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(usageJSON), &wantUsage); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotUsage, wantUsage) {
		t.Fatalf("usage detail changed: got=%#v want=%#v", gotUsage, wantUsage)
	}
	promptJSON, ok := item["prompt"].(string)
	if !ok || promptJSON == "" {
		t.Fatalf("saved prompt missing: %#v", item)
	}
	if strings.Contains(promptJSON, "PRIVATE_BASE64_IMAGE_PAYLOAD") || strings.Contains(promptJSON, "data:image/png") {
		t.Fatalf("data URL image leaked into saved prompt: %s", promptJSON)
	}
	if !strings.Contains(promptJSON, "classify this") || !strings.Contains(promptJSON, publicURL) || !strings.Contains(promptJSON, "[redacted]") {
		t.Fatalf("saved prompt did not preserve text/public URL or placeholder: %s", promptJSON)
	}
	encoded, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encoded, []byte("synthetic-decisions-usage-credential")) {
		t.Fatalf("provider credential persisted in request log")
	}
}

func TestDecisionsModelCatalogRequiresExplicitMetadataEvidence(t *testing.T) {
	store := testStore(t)
	openaiRoute := decisionsTestRoute(t, store, "decisions-catalog", ProtocolOpenAI, "gpt-6-luna")
	anthropicRoute := decisionsTestRoute(t, store, "decisions-catalog-anthropic", ProtocolAnthropic, "claude-sonnet-4-5")
	if _, err := store.db.Exec(`UPDATE provider_models SET metadata_json=? WHERE id=?`, `{"supported_endpoints":["decisions"]}`, anthropicRoute.ProviderModelID); err != nil {
		t.Fatal(err)
	}
	token := nativeHandlerKey(t, store, "decisions-catalog", KeyInput{})
	server := testServer(t, store)
	nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
		t.Fatalf("model catalog reached upstream: %s", r.URL)
		return nil, nil
	})
	for _, tc := range []struct {
		name          string
		metadata      string
		wantDecisions bool
	}{
		{"no metadata despite model name", `{}`, false},
		{"explicit false", `{"supported_endpoints":{"decisions":false}}`, false},
		{"chat only", `{"supported_endpoints":["/v1/chat/completions"]}`, false},
		{"array short name", `{"supported_endpoints":["decisions"]}`, true},
		{"array full path", `{"supported_endpoints":["/v1/decisions"]}`, true},
		{"map evidence", `{"supported_endpoints":{"decisions":true}}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := store.db.Exec(`UPDATE provider_models SET metadata_json=? WHERE id=?`, tc.metadata, openaiRoute.ProviderModelID); err != nil {
				t.Fatal(err)
			}
			w := request(server.Handler(), http.MethodGet, "/v1/models", "api.example.invalid", token, nil)
			nativeHandlerRequireStatus(t, w, 200)
			var catalog struct {
				Data []struct {
					ID        string   `json:"id"`
					Endpoints []string `json:"supported_endpoints"`
				} `json:"data"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &catalog); err != nil {
				t.Fatal(err)
			}
			found := false
			for _, model := range catalog.Data {
				advertised := false
				for _, endpoint := range model.Endpoints {
					advertised = advertised || endpoint == decisionsTestEndpoint
				}
				if model.ID == openaiRoute.Alias {
					found = true
					if advertised != tc.wantDecisions {
						t.Fatalf("decisions advertised=%t want=%t metadata=%s endpoints=%v", advertised, tc.wantDecisions, tc.metadata, model.Endpoints)
					}
					if tc.wantDecisions && !reflect.DeepEqual(model.Endpoints, []string{decisionsTestEndpoint}) {
						t.Fatalf("unexpected endpoints=%v", model.Endpoints)
					}
				}
				if model.ID == anthropicRoute.Alias && advertised {
					t.Fatalf("unsupported protocol advertised decisions: %#v", model)
				}
			}
			if !found {
				t.Fatalf("decisions alias missing: %s", w.Body.String())
			}
		})
	}
}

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
	"time"
)

type nativeHandlerRoundTripper func(*http.Request) (*http.Response, error)

func (f nativeHandlerRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func nativeHandlerRoute(t *testing.T, store *Store, name string) (Provider, Route) {
	t.Helper()
	ctx := context.Background()
	provider, err := store.CreateProvider(ctx, ProviderInput{Name: name, Protocol: ProtocolOpenAI, BaseURL: "https://" + name + ".example/v1", APIKey: "synthetic-" + name + "-credential"})
	if err != nil {
		t.Fatal(err)
	}
	model, err := store.AddManualModel(ctx, provider.ID, "actual-"+name)
	if err != nil {
		t.Fatal(err)
	}
	route, err := store.CreateRoute(ctx, RouteInput{ProviderModelID: model.ID, Alias: "alias-" + name, Enabled: true, PublicVisible: true, CostType: "free", Capabilities: Capabilities{Chat: "unsupported", Streaming: "unsupported", Tools: "unsupported", Reasoning: "unsupported"}})
	if err != nil {
		t.Fatal(err)
	}
	return provider, route
}

func nativeHandlerKey(t *testing.T, store *Store, name string, in KeyInput) string {
	t.Helper()
	in.Name, in.Enabled = name, boolp(true)
	if in.PermissionMode == "" {
		in.PermissionMode = "all"
	}
	token := "sk-gw-synthetic-native-" + name
	if _, err := store.CreateKey(context.Background(), in, token); err != nil {
		t.Fatal(err)
	}
	return token
}

func nativeHandlerTransport(server *Server, f nativeHandlerRoundTripper) {
	// Both request modes must stay inside the fake transport even if the
	// implementation chooses a separate client for streaming headers.
	server.gateway.httpClient(10 * time.Second).Transport = f
}

func nativeHandlerJSON(r *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}
}

func nativeHandlerRequireStatus(t *testing.T, response *httptest.ResponseRecorder, want int) {
	t.Helper()
	if response.Code != want {
		t.Fatalf("status=%d want=%d body=%s", response.Code, want, response.Body.String())
	}
}

func TestNativeHandlerPreservesOpaqueFieldsAndRewritesOnlyModel(t *testing.T) {
	store := testStore(t)
	_, route := nativeHandlerRoute(t, store, "opaque")
	token := nativeHandlerKey(t, store, "opaque", KeyInput{})
	server := testServer(t, store)
	payload := `{"model":"alias-opaque","input":[{"type":"reasoning","id":"rs_input","encrypted_content":"opaque+/==","summary":[],"future_item":{"x":1}},{"type":"future_input","value":[true,null,3]}],"tools":[{"type":"future_tool","arbitrary":{"schema":{"extra":true}}}],"reasoning":{"effort":"high","summary":"detailed","future_option":"keep"},"future_top":{"nested":[1,"two",null]},"include":["reasoning.encrypted_content"],"store":true}`
	upstream := `{"id":"resp_opaque","object":"response","status":"completed","output":[{"id":"rs_opaque","type":"reasoning","encrypted_content":"upstream+/==","future_output":true}],"future_response":{"keep":true}}`
	var got map[string]any
	nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/v1/responses" {
			t.Fatalf("upstream path=%s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer synthetic-opaque-credential" {
			t.Fatal("provider credential was not selected")
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		return nativeHandlerJSON(r, 200, upstream), nil
	})
	w := request(server.Handler(), "POST", "/v1/responses", "api.example.invalid", token, []byte(payload))
	nativeHandlerRequireStatus(t, w, 200)
	var want map[string]any
	if err := json.Unmarshal([]byte(payload), &want); err != nil {
		t.Fatal(err)
	}
	want["model"] = route.UpstreamModel
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("native payload changed: got=%#v want=%#v", got, want)
	}
	if w.Body.String() != upstream {
		t.Fatalf("opaque response changed: %s", w.Body.String())
	}
}

func TestNativeHandlerOwnershipIsIndistinguishableFromUnknown(t *testing.T) {
	store := testStore(t)
	_, _ = nativeHandlerRoute(t, store, "ownership")
	owner := nativeHandlerKey(t, store, "owner", KeyInput{})
	other := nativeHandlerKey(t, store, "other", KeyInput{})
	server := testServer(t, store)
	calls := 0
	nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
		calls++
		return nativeHandlerJSON(r, 200, `{"id":"resp_private","object":"response","status":"completed"}`), nil
	})
	nativeHandlerRequireStatus(t, request(server.Handler(), "POST", "/v1/responses", "api.example.invalid", owner, []byte(`{"model":"alias-ownership","input":"hello"}`)), 200)
	known := request(server.Handler(), "GET", "/v1/responses/resp_private", "api.example.invalid", other, nil)
	unknown := request(server.Handler(), "GET", "/v1/responses/resp_unknown", "api.example.invalid", other, nil)
	nativeHandlerRequireStatus(t, known, 404)
	nativeHandlerRequireStatus(t, unknown, 404)
	if known.Body.String() != unknown.Body.String() {
		t.Fatalf("ownership leaks existence: known=%s unknown=%s", known.Body, unknown.Body)
	}
	if calls != 1 {
		t.Fatalf("unauthorized lookup reached upstream: calls=%d", calls)
	}
	nativeHandlerRequireStatus(t, request(server.Handler(), "GET", "/v1/responses/resp_private", "api.example.invalid", owner, nil), 200)
}

func TestNativeHandlerContinuationPinsAccountAndCredential(t *testing.T) {
	store := testStore(t)
	provider, first := nativeHandlerRoute(t, store, "first")
	_, second := nativeHandlerRoute(t, store, "second")
	group, err := store.CreateGroup(context.Background(), "native-pool", []int64{first.ID, second.ID}, true)
	if err != nil {
		t.Fatal(err)
	}
	token := nativeHandlerKey(t, store, "continuation", KeyInput{})
	server := testServer(t, store)
	var hosts []string
	nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
		hosts = append(hosts, r.URL.Host)
		id := "resp_initial"
		if len(hosts) > 1 {
			id = "resp_continued"
		}
		return nativeHandlerJSON(r, 200, `{"id":"`+id+`","object":"response","status":"completed"}`), nil
	})
	nativeHandlerRequireStatus(t, request(server.Handler(), "POST", "/v1/responses", "api.example.invalid", token, []byte(`{"model":"native-pool","input":"hello"}`)), 200)
	if _, err := store.UpdateGroup(context.Background(), group.ID, group.Name, true, true, []int64{second.ID, first.ID}); err != nil {
		t.Fatal(err)
	}
	nativeHandlerRequireStatus(t, request(server.Handler(), "POST", "/v1/responses", "api.example.invalid", token, []byte(`{"model":"native-pool","previous_response_id":"resp_initial","input":"next"}`)), 200)
	if !reflect.DeepEqual(hosts, []string{"first.example", "first.example"}) {
		t.Fatalf("continuation moved accounts: %v", hosts)
	}
	if _, err := store.UpdateProvider(context.Background(), provider.ID, ProviderInput{Name: provider.Name, Protocol: provider.Protocol, BaseURL: provider.BaseURL, APIKey: "synthetic-rotated-credential"}); err != nil {
		t.Fatal(err)
	}
	w := request(server.Handler(), "POST", "/v1/responses", "api.example.invalid", token, []byte(`{"model":"native-pool","previous_response_id":"resp_initial","input":"after rotation"}`))
	nativeHandlerRequireStatus(t, w, 404)
	if len(hosts) != 2 {
		t.Fatalf("rotated credential forwarded historical ID: %v", hosts)
	}
}

func TestNativeHandlerOwnershipRechecksCurrentModelACL(t *testing.T) {
	store := testStore(t)
	_, _ = nativeHandlerRoute(t, store, "acl")
	_, other := nativeHandlerRoute(t, store, "allowed")
	token := nativeHandlerKey(t, store, "acl", KeyInput{})
	server := testServer(t, store)
	calls := 0
	nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
		calls++
		return nativeHandlerJSON(r, 200, `{"id":"resp_acl","object":"response","status":"completed"}`), nil
	})
	nativeHandlerRequireStatus(t, request(server.Handler(), "POST", "/v1/responses", "api.example.invalid", token, []byte(`{"model":"alias-acl","input":"hello"}`)), 200)
	key, err := store.AuthenticateKey(context.Background(), token)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateKey(context.Background(), key.ID, KeyInput{Name: key.Name, Enabled: boolp(true), PermissionMode: "selected", AllowedModels: []string{other.Alias}}); err != nil {
		t.Fatal(err)
	}
	nativeHandlerRequireStatus(t, request(server.Handler(), "GET", "/v1/responses/resp_acl", "api.example.invalid", token, nil), 404)
	if calls != 1 {
		t.Fatalf("revoked model ACL reached upstream: calls=%d", calls)
	}
}

func TestNativeHandlerOutputItemReferencesAreOwned(t *testing.T) {
	store := testStore(t)
	_, _ = nativeHandlerRoute(t, store, "items")
	owner := nativeHandlerKey(t, store, "item-owner", KeyInput{})
	other := nativeHandlerKey(t, store, "item-other", KeyInput{})
	server := testServer(t, store)
	calls := 0
	nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
		calls++
		return nativeHandlerJSON(r, 200, `{"id":"resp_items","object":"response","status":"completed","output":[{"id":"rs_private","type":"reasoning","encrypted_content":"ciphertext"}]}`), nil
	})
	nativeHandlerRequireStatus(t, request(server.Handler(), "POST", "/v1/responses", "api.example.invalid", owner, []byte(`{"model":"alias-items","input":"hello"}`)), 200)
	body := []byte(`{"model":"alias-items","input":[{"type":"item_reference","id":"rs_private"}]}`)
	nativeHandlerRequireStatus(t, request(server.Handler(), "POST", "/v1/responses", "api.example.invalid", other, body), 404)
	if calls != 1 {
		t.Fatalf("foreign item reference forwarded: calls=%d", calls)
	}
	nativeHandlerRequireStatus(t, request(server.Handler(), "POST", "/v1/responses", "api.example.invalid", owner, body), 200)
	if calls != 2 {
		t.Fatalf("owned item was not forwarded: calls=%d", calls)
	}
}

func TestNativeHandlerMixedItemsEnforceReferenceOwnership(t *testing.T) {
	store := testStore(t)
	nativeHandlerRoute(t, store, "mixed-items")
	owner := nativeHandlerKey(t, store, "mixed-owner", KeyInput{})
	other := nativeHandlerKey(t, store, "mixed-other", KeyInput{})
	server := testServer(t, store)
	handler := server.Handler()
	const host = "api.example.invalid"
	calls := 0
	var forwarded []byte
	nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
		calls++
		var err error
		forwarded, err = io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		if calls == 1 {
			return nativeHandlerJSON(r, 200, `{"id":"resp_seed","object":"response","status":"completed","output":[{"id":"rs_private","type":"reasoning"}]}`), nil
		}
		if r.URL.Path == "/v1/conversations" {
			return nativeHandlerJSON(r, 200, `{"id":"conv_mixed","object":"conversation"}`), nil
		}
		return nativeHandlerJSON(r, 200, `{"id":"resp_followup","object":"response","status":"completed","output_text":"synthetic private result"}`), nil
	})
	nativeHandlerRequireStatus(t, request(handler, "POST", "/v1/responses", host, owner, []byte(`{"model":"alias-mixed-items","input":"seed"}`)), 200)
	unknown := request(handler, "POST", "/v1/responses", host, other, []byte(`{"model":"alias-mixed-items","input":[{"type":"item_reference","id":"rs_unknown"}]}`))
	nativeHandlerRequireStatus(t, unknown, 404)

	for _, tc := range []struct {
		name, path, body string
	}{
		{"input", "/v1/responses", `{"model":"alias-mixed-items","input":[{"type":"item_reference","id":"rs_private"},{"type":"future_input","id":123}]}`},
		{"items", "/v1/conversations", `{"items":[{"type":"future_input","id":123},{"id":"rs_private"}]}`},
		{"null type", "/v1/responses", `{"model":"alias-mixed-items","input":[true,{"type":null,"id":"rs_private"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := calls
			w := request(handler, "POST", tc.path, host, other, []byte(tc.body))
			if w.Code != 404 || w.Body.String() != unknown.Body.String() || calls != before {
				t.Errorf("foreign reference: status=%d upstream calls=%d body=%s", w.Code, calls-before, w.Body.String())
			}
			before = calls
			nativeHandlerRequireStatus(t, request(handler, "POST", tc.path, host, owner, []byte(tc.body)), 200)
			if calls != before+1 || !bytes.Contains(forwarded, []byte(`"id":"rs_private"`)) {
				t.Fatalf("owned reference not forwarded: upstream calls=%d body=%s", calls-before, forwarded)
			}
		})
	}

	for _, item := range []string{`{"type":"item_reference"}`, `{"type":"item_reference","id":123}`, `{"id":123}`} {
		t.Run(item, func(t *testing.T) {
			before := calls
			body := []byte(`{"model":"alias-mixed-items","input":[` + item + `]}`)
			w := request(handler, "POST", "/v1/responses", host, owner, body)
			if w.Code != 404 || w.Body.String() != unknown.Body.String() || calls != before {
				t.Errorf("malformed reference: status=%d upstream calls=%d body=%s", w.Code, calls-before, w.Body.String())
			}
		})
	}
}

func TestNativeHandlerDeleteRevokesBinding(t *testing.T) {
	store := testStore(t)
	_, _ = nativeHandlerRoute(t, store, "delete")
	token := nativeHandlerKey(t, store, "delete", KeyInput{})
	server := testServer(t, store)
	calls := 0
	nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method == "DELETE" {
			return nativeHandlerJSON(r, 200, `{"id":"resp_delete","object":"response.deleted","deleted":true}`), nil
		}
		return nativeHandlerJSON(r, 200, `{"id":"resp_delete","object":"response","status":"completed"}`), nil
	})
	nativeHandlerRequireStatus(t, request(server.Handler(), "POST", "/v1/responses", "api.example.invalid", token, []byte(`{"model":"alias-delete","input":"hello"}`)), 200)
	nativeHandlerRequireStatus(t, request(server.Handler(), "DELETE", "/v1/responses/resp_delete", "api.example.invalid", token, nil), 200)
	nativeHandlerRequireStatus(t, request(server.Handler(), "GET", "/v1/responses/resp_delete", "api.example.invalid", token, nil), 404)
	if calls != 2 {
		t.Fatalf("deleted object was forwarded again: calls=%d", calls)
	}
}

func TestNativeHandlerRateLimitsAndLogsWithoutOpaqueContent(t *testing.T) {
	store := testStore(t)
	_, _ = nativeHandlerRoute(t, store, "logging")
	one := 1
	token := nativeHandlerKey(t, store, "logging", KeyInput{RPMLimit: &one, SaveContent: true})
	server := testServer(t, store)
	calls := 0
	nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
		calls++
		return nativeHandlerJSON(r, 200, `{"id":"resp_logging","object":"response","status":"completed","usage":{"input_tokens":13,"output_tokens":7,"total_tokens":20},"output":[{"id":"rs_log","type":"reasoning","encrypted_content":"private-output"}]}`), nil
	})
	body := []byte(`{"model":"alias-logging","input":"private-input"}`)
	first := request(server.Handler(), "POST", "/v1/responses", "api.example.invalid", token, body)
	nativeHandlerRequireStatus(t, first, 200)
	nativeHandlerRequireStatus(t, request(server.Handler(), "POST", "/v1/responses", "api.example.invalid", token, body), 429)
	if calls != 1 {
		t.Fatalf("rate-limited request forwarded: calls=%d", calls)
	}
	logs, err := store.ListRequestLogs(context.Background(), LogFilter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	items := logs["items"].([]map[string]any)
	if len(items) != 1 {
		t.Fatalf("logs=%#v", logs)
	}
	item := items[0]
	if item["id"] != first.Header().Get("X-Request-ID") || item["success"] != true || item["http_status"] != 200 || item["model"] != "alias-logging" || item["input_tokens"] != int64(13) || item["output_tokens"] != int64(7) {
		t.Fatalf("native log lost request metadata or usage: %#v", item)
	}
	if _, ok := item["prompt"]; ok {
		t.Fatalf("opaque request content persisted: %#v", item)
	}
	if _, ok := item["response"]; ok {
		t.Fatalf("opaque response content persisted: %#v", item)
	}
}

func TestNativeHandlerConversationsRequireUnambiguousAccount(t *testing.T) {
	store := testStore(t)
	_, _ = nativeHandlerRoute(t, store, "conversation")
	token := nativeHandlerKey(t, store, "conversation", KeyInput{})
	server := testServer(t, store)
	var hosts []string
	nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
		hosts = append(hosts, r.URL.Host)
		return nativeHandlerJSON(r, 200, `{"id":"conv_fixture","object":"conversation","metadata":{"opaque":true}}`), nil
	})
	nativeHandlerRequireStatus(t, request(server.Handler(), "POST", "/v1/conversations", "api.example.invalid", token, []byte(`{"metadata":{"opaque":true}}`)), 200)
	_, _ = nativeHandlerRoute(t, store, "different")
	ambiguous := request(server.Handler(), "POST", "/v1/conversations", "api.example.invalid", token, []byte(`{}`))
	nativeHandlerRequireStatus(t, ambiguous, 400)
	if !strings.Contains(ambiguous.Body.String(), "native_account_ambiguous") {
		t.Fatalf("missing ambiguity explanation: %s", ambiguous.Body.String())
	}
	if len(hosts) != 1 {
		t.Fatalf("ambiguous account forwarded: %v", hosts)
	}
	r := httptest.NewRequest("POST", "/v1/conversations", bytes.NewBufferString(`{}`))
	r.Host = "api.example.invalid"
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Gateway-Model", "alias-conversation")
	w := httptest.NewRecorder()
	server.Handler().ServeHTTP(w, r)
	nativeHandlerRequireStatus(t, w, 200)
	if !reflect.DeepEqual(hosts, []string{"conversation.example", "conversation.example"}) {
		t.Fatalf("explicit conversation route ignored: %v", hosts)
	}
	nativeHandlerRequireStatus(t, request(server.Handler(), "GET", "/v1/conversations/conv_fixture", "api.example.invalid", token, nil), 200)
}

func TestNativeHandlerDoesNotRetryOrFallBack(t *testing.T) {
	store := testStore(t)
	_, first := nativeHandlerRoute(t, store, "failed")
	_, second := nativeHandlerRoute(t, store, "fallback")
	if _, err := store.CreateGroup(context.Background(), "native-no-fallback", []int64{first.ID, second.ID}, true); err != nil {
		t.Fatal(err)
	}
	token := nativeHandlerKey(t, store, "no-fallback", KeyInput{})
	server := testServer(t, store)
	calls := 0
	nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
		calls++
		return nativeHandlerJSON(r, 503, `{"error":{"message":"temporarily unavailable","type":"server_error"}}`), nil
	})
	w := request(server.Handler(), "POST", "/v1/responses", "api.example.invalid", token, []byte(`{"model":"native-no-fallback","input":"hello"}`))
	if w.Code < 400 {
		t.Fatalf("failed native request succeeded: %d %s", w.Code, w.Body.String())
	}
	if calls != 1 {
		t.Fatalf("native request retried or failed over: calls=%d", calls)
	}
}

func TestNativeHandlerReasoningPolicyPreservesNativeOptions(t *testing.T) {
	store := testStore(t)
	_, route := nativeHandlerRoute(t, store, "reasoning")
	efforts := []string{"low", "high"}
	if _, err := store.UpdateRoute(context.Background(), route.ID, RouteInput{ProviderModelID: route.ProviderModelID, Alias: route.Alias, Enabled: true, PublicVisible: true, CostType: "free", Capabilities: Capabilities{Reasoning: "supported"}, SupportedReasoningEfforts: &efforts}); err != nil {
		t.Fatal(err)
	}
	token := nativeHandlerKey(t, store, "reasoning", KeyInput{ReasoningPolicy: &KeyReasoningPolicy{Default: KeyReasoningRule{Mode: "force", Effort: "high"}}})
	server := testServer(t, store)
	nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
		var body struct {
			Reasoning map[string]any   `json:"reasoning"`
			Input     []map[string]any `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(body.Reasoning, map[string]any{"effort": "high", "summary": "detailed", "future": true}) {
			t.Fatalf("reasoning options changed: %#v", body.Reasoning)
		}
		if len(body.Input) != 1 || body.Input[0]["encrypted_content"] != "opaque+/==" {
			t.Fatalf("encrypted item changed: %#v", body.Input)
		}
		return nativeHandlerJSON(r, 200, `{"id":"resp_reasoning","object":"response","status":"completed"}`), nil
	})
	nativeHandlerRequireStatus(t, request(server.Handler(), "POST", "/v1/responses", "api.example.invalid", token, []byte(`{"model":"alias-reasoning","reasoning":{"effort":"low","summary":"detailed","future":true},"input":[{"type":"reasoning","encrypted_content":"opaque+/=="}]}`)), 200)
}

func TestNativeHandlerModelCatalogAdvertisesResponsesOnlyWithEndpointEvidence(t *testing.T) {
	store := testStore(t)
	_, route := nativeHandlerRoute(t, store, "catalog-evidence")
	token := nativeHandlerKey(t, store, "catalog-evidence", KeyInput{})
	server := testServer(t, store)
	nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
		t.Fatalf("model catalog unexpectedly reached upstream: %s", r.URL)
		return nil, nil
	})
	for _, tc := range []struct {
		name          string
		metadata      string
		wantResponses bool
	}{
		{"unknown", `{}`, false},
		{"unrelated_flag", `{"responses":true}`, false},
		{"explicit_false", `{"supported_endpoints":{"responses":false}}`, false},
		{"chat_only", `{"supported_endpoints":["/v1/chat/completions"]}`, false},
		{"map_evidence", `{"supported_endpoints":{"responses":true}}`, true},
		{"array_evidence", `{"supported_endpoints":["/v1/responses"]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := store.db.Exec(`UPDATE provider_models SET metadata_json=? WHERE id=?`, tc.metadata, route.ProviderModelID); err != nil {
				t.Fatal(err)
			}
			w := request(server.Handler(), "GET", "/v1/models", "api.example.invalid", token, nil)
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
				if model.ID != route.Alias {
					continue
				}
				found = true
				advertised := false
				for _, endpoint := range model.Endpoints {
					if endpoint == "/v1/responses" {
						advertised = true
					}
				}
				if advertised != tc.wantResponses {
					t.Fatalf("responses advertised=%t want=%t metadata=%s endpoints=%v", advertised, tc.wantResponses, tc.metadata, model.Endpoints)
				}
			}
			if !found {
				t.Fatalf("model alias disappeared from catalog: %s", w.Body.String())
			}
		})
	}
}

func TestNativeHandlerItemReferencesWithOptionalTypeRemainOwned(t *testing.T) {
	store := testStore(t)
	_, _ = nativeHandlerRoute(t, store, "optional-reference")
	owner := nativeHandlerKey(t, store, "optional-reference-owner", KeyInput{})
	other := nativeHandlerKey(t, store, "optional-reference-other", KeyInput{})
	server := testServer(t, store)
	calls := 0
	nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
		calls++
		return nativeHandlerJSON(r, 200, `{"id":"resp_optional_reference","object":"response","status":"completed","output":[{"id":"rs_private","type":"reasoning","encrypted_content":"opaque"}]}`), nil
	})
	nativeHandlerRequireStatus(t, request(server.Handler(), "POST", "/v1/responses", "api.example.invalid", owner, []byte(`{"model":"alias-optional-reference","input":"hello"}`)), 200)
	unknown := request(server.Handler(), "POST", "/v1/responses", "api.example.invalid", other, []byte(`{"model":"alias-optional-reference","input":[{"id":"rs_unknown"}]}`))
	nativeHandlerRequireStatus(t, unknown, 404)
	for _, reference := range []string{`{"id":"rs_private"}`, `{"id":"rs_private","type":null}`} {
		w := request(server.Handler(), "POST", "/v1/responses", "api.example.invalid", other, []byte(`{"model":"alias-optional-reference","input":[`+reference+`]}`))
		nativeHandlerRequireStatus(t, w, 404)
		if w.Body.String() != unknown.Body.String() {
			t.Fatalf("optional reference leaks ownership: reference=%s got=%s unknown=%s", reference, w.Body.String(), unknown.Body.String())
		}
	}
	if calls != 1 {
		t.Fatalf("optional-type foreign or unknown reference reached upstream: calls=%d", calls)
	}
	for _, reference := range []string{`{"id":"rs_private"}`, `{"id":"rs_private","type":null}`} {
		nativeHandlerRequireStatus(t, request(server.Handler(), "POST", "/v1/responses", "api.example.invalid", owner, []byte(`{"model":"alias-optional-reference","input":[`+reference+`]}`)), 200)
	}
	if calls != 3 {
		t.Fatalf("optional-type owned references were not forwarded: calls=%d", calls)
	}
}

func TestNativeHandlerConversationItemReferencesRemainOwned(t *testing.T) {
	store := testStore(t)
	_, _ = nativeHandlerRoute(t, store, "conversation-reference")
	owner := nativeHandlerKey(t, store, "conversation-reference-owner", KeyInput{})
	other := nativeHandlerKey(t, store, "conversation-reference-other", KeyInput{})
	server := testServer(t, store)
	calls := 0
	nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Path == "/v1/responses" {
			return nativeHandlerJSON(r, 200, `{"id":"resp_conversation_reference","object":"response","status":"completed","output":[{"id":"rs_private","type":"reasoning","encrypted_content":"opaque"}]}`), nil
		}
		return nativeHandlerJSON(r, 200, `{"id":"conv_other","object":"conversation"}`), nil
	})
	nativeHandlerRequireStatus(t, request(server.Handler(), "POST", "/v1/responses", "api.example.invalid", owner, []byte(`{"model":"alias-conversation-reference","input":"hello"}`)), 200)
	// The second key owns the containing conversation. The item reference must
	// still be authorized separately from that conversation.
	nativeHandlerRequireStatus(t, request(server.Handler(), "POST", "/v1/conversations", "api.example.invalid", other, []byte(`{}`)), 200)
	for _, path := range []string{"/v1/conversations", "/v1/conversations/conv_other/items"} {
		t.Run(path, func(t *testing.T) {
			unknown := request(server.Handler(), "POST", path, "api.example.invalid", other, []byte(`{"items":[{"id":"rs_unknown"}]}`))
			nativeHandlerRequireStatus(t, unknown, 404)
			for _, reference := range []string{`{"id":"rs_private","type":"item_reference"}`, `{"id":"rs_private"}`, `{"id":"rs_private","type":null}`} {
				w := request(server.Handler(), "POST", path, "api.example.invalid", other, []byte(`{"items":[`+reference+`]}`))
				nativeHandlerRequireStatus(t, w, 404)
				if w.Body.String() != unknown.Body.String() {
					t.Fatalf("conversation item leaks ownership: reference=%s got=%s unknown=%s", reference, w.Body.String(), unknown.Body.String())
				}
			}
		})
	}
	if calls != 2 {
		t.Fatalf("conversation foreign or unknown item reference reached upstream: calls=%d", calls)
	}
}

func TestNativeHandlerPreservesUpstreamClientErrorStatusAndRetryAfter(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusTooManyRequests} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			store := testStore(t)
			_, _ = nativeHandlerRoute(t, store, "upstream-error")
			token := nativeHandlerKey(t, store, "upstream-error", KeyInput{})
			server := testServer(t, store)
			calls := 0
			nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
				calls++
				response := nativeHandlerJSON(r, status, `{"error":{"message":"native request rejected","type":"invalid_request_error","code":"native_fixture_error"}}`)
				if status == http.StatusTooManyRequests {
					response.Header.Set("Retry-After", "17")
				}
				return response, nil
			})
			w := request(server.Handler(), "POST", "/v1/responses", "api.example.invalid", token, []byte(`{"model":"alias-upstream-error","input":"hello"}`))
			nativeHandlerRequireStatus(t, w, status)
			if status == http.StatusTooManyRequests && w.Header().Get("Retry-After") != "17" {
				t.Fatalf("Retry-After=%q want=17", w.Header().Get("Retry-After"))
			}
			var body struct {
				Error map[string]any `json:"error"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Error == nil {
				t.Fatalf("native error envelope lost: body=%s err=%v", w.Body.String(), err)
			}
			if calls != 1 {
				t.Fatalf("native client error retried: calls=%d", calls)
			}
		})
	}
}

func TestNativeHandlerRetrievePreservesUsageWithoutCountingInferenceAgain(t *testing.T) {
	store := testStore(t)
	_, route := nativeHandlerRoute(t, store, "retrieve-usage")
	inputPrice, outputPrice := int64(2_000_000), int64(3_000_000)
	if _, err := store.UpdateRoute(context.Background(), route.ID, RouteInput{ProviderModelID: route.ProviderModelID, Alias: route.Alias, Enabled: true, PublicVisible: true, CostType: "paid", InputPriceNano: &inputPrice, OutputPriceNano: &outputPrice}); err != nil {
		t.Fatal(err)
	}
	token := nativeHandlerKey(t, store, "retrieve-usage", KeyInput{})
	server := testServer(t, store)
	upstream := `{"id":"resp_retrieve_usage","object":"response","status":"completed","usage":{"input_tokens":13,"output_tokens":7,"total_tokens":20,"output_tokens_details":{"reasoning_tokens":3}},"output":[]}`
	calls := 0
	nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
		calls++
		return nativeHandlerJSON(r, 200, upstream), nil
	})
	created := request(server.Handler(), "POST", "/v1/responses", "api.example.invalid", token, []byte(`{"model":"alias-retrieve-usage","input":"hello"}`))
	nativeHandlerRequireStatus(t, created, 200)
	retrieved := request(server.Handler(), "GET", "/v1/responses/resp_retrieve_usage", "api.example.invalid", token, nil)
	nativeHandlerRequireStatus(t, retrieved, 200)
	if retrieved.Body.String() != upstream {
		t.Fatalf("retrieval changed original response or usage: %s", retrieved.Body.String())
	}
	logs, err := store.ListRequestLogs(context.Background(), LogFilter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	items := logs["items"].([]map[string]any)
	if len(items) != 2 {
		t.Fatalf("logs=%#v", logs)
	}
	byID := make(map[string]map[string]any)
	for _, item := range items {
		byID[item["id"].(string)] = item
	}
	createLog, retrieveLog := byID[created.Header().Get("X-Request-ID")], byID[retrieved.Header().Get("X-Request-ID")]
	if createLog["input_tokens"] != int64(13) || createLog["output_tokens"] != int64(7) || createLog["cost_nano"] != int64(47) {
		t.Fatalf("creation usage or cost missing: %#v", createLog)
	}
	if retrieveLog["success"] != true || retrieveLog["http_status"] != 200 || retrieveLog["usage_quality"] != "unknown" {
		t.Fatalf("retrieval log lost successful request metadata or unknown usage quality: %#v", retrieveLog)
	}
	for _, field := range []string{"input_tokens", "output_tokens", "reasoning_tokens", "cost_nano"} {
		if value, exists := retrieveLog[field]; exists && value != nil {
			t.Fatalf("retrieval counted prior inference %s=%#v: %#v", field, value, retrieveLog)
		}
	}
	var totalInput, totalOutput, totalCost int64
	if err := store.db.QueryRow(`SELECT SUM(input_tokens),SUM(output_tokens),SUM(cost_nano) FROM request_logs`).Scan(&totalInput, &totalOutput, &totalCost); err != nil {
		t.Fatal(err)
	}
	if totalInput != 13 || totalOutput != 7 || totalCost != 47 || calls != 2 {
		t.Fatalf("retrieval inflated totals or request count: input=%d output=%d cost=%d calls=%d", totalInput, totalOutput, totalCost, calls)
	}
}

func TestNativeHandlerConversationRediscoveryRenewsExpiredItemOnlyForSameAccount(t *testing.T) {
	store := testStore(t)
	_, original := nativeHandlerRoute(t, store, "rediscover-original")
	_, _ = nativeHandlerRoute(t, store, "rediscover-other")
	token := nativeHandlerKey(t, store, "rediscover", KeyInput{})
	server := testServer(t, store)
	items := `{"object":"list","data":[{"id":"rs_rediscover","type":"reasoning","encrypted_content":"opaque-original"}],"has_more":false}`
	nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/responses" {
			return nativeHandlerJSON(r, 200, `{"id":"resp_rediscover","object":"response","status":"completed","output":[{"id":"rs_rediscover","type":"reasoning","encrypted_content":"opaque-original"}]}`), nil
		}
		if strings.HasSuffix(r.URL.Path, "/items") {
			return nativeHandlerJSON(r, 200, items), nil
		}
		id := "conv_rediscover_original"
		if r.URL.Host == "rediscover-other.example" {
			id = "conv_rediscover_other"
		}
		return nativeHandlerJSON(r, 200, `{"id":"`+id+`","object":"conversation"}`), nil
	})
	nativeHandlerRequireStatus(t, request(server.Handler(), "POST", "/v1/responses", "api.example.invalid", token, []byte(`{"model":"alias-rediscover-original","input":"hello"}`)), 200)
	for _, model := range []string{"alias-rediscover-original", "alias-rediscover-other"} {
		nativeHandlerRequireStatus(t, request(server.Handler(), "POST", "/v1/conversations", "api.example.invalid", token, []byte(`{"model":"`+model+`"}`)), 200)
	}
	key, err := store.AuthenticateKey(context.Background(), token)
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour).UnixMilli()
	expire := func() {
		t.Helper()
		if _, err := store.db.Exec(`UPDATE native_response_owners SET expires_at=? WHERE key_id=? AND kind='item' AND object_id='rs_rediscover'`, past, key.ID); err != nil {
			t.Fatal(err)
		}
	}
	expire()
	w := request(server.Handler(), "GET", "/v1/conversations/conv_rediscover_original/items", "api.example.invalid", token, nil)
	nativeHandlerRequireStatus(t, w, 200)
	if w.Body.String() != items {
		t.Fatalf("same-account rediscovery changed items: %s", w.Body.String())
	}
	var expiry any
	var account string
	var routeID int64
	readBinding := func() {
		t.Helper()
		if err := store.db.QueryRow(`SELECT route_id,account_fingerprint,expires_at FROM native_response_owners WHERE key_id=? AND kind='item' AND object_id='rs_rediscover'`, key.ID).Scan(&routeID, &account, &expiry); err != nil {
			t.Fatal(err)
		}
	}
	readBinding()
	if expiry != nil || routeID != original.ID || account != nativeAccountFingerprint(original) {
		t.Fatalf("same-account rediscovery failed to restore permanent original binding: route=%d account=%s expiry=%#v", routeID, account, expiry)
	}
	// An expired collision must retain the original account just as a live
	// collision does; rediscovery must never transfer an upstream object ID.
	expire()
	foreign := request(server.Handler(), "GET", "/v1/conversations/conv_rediscover_other/items", "api.example.invalid", token, nil)
	if foreign.Code < 400 {
		t.Fatalf("different account rebound expired item: %d %s", foreign.Code, foreign.Body.String())
	}
	if foreign.Body.String() == items {
		t.Fatal("different-account item payload escaped registration failure")
	}
	readBinding()
	if expiry != past || routeID != original.ID || account != nativeAccountFingerprint(original) {
		t.Fatalf("different account changed expired binding: route=%d account=%s expiry=%#v want=%d", routeID, account, expiry, past)
	}
}

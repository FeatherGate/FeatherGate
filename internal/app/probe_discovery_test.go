package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestOpenAIEndpointURLAcceptsCommonBaseForms(t *testing.T) {
	tests := []struct {
		name     string
		base     string
		resource string
		want     string
	}{
		{name: "DeepSeek documented base", base: "https://api.deepseek.com", resource: "models", want: "https://api.deepseek.com/models"},
		{name: "DeepSeek versioned base", base: "https://api.deepseek.com/v1", resource: "models", want: "https://api.deepseek.com/v1/models"},
		{name: "proxy versioned base", base: "https://proxy.example/tenant/v1/", resource: "models", want: "https://proxy.example/tenant/v1/models"},
		{name: "complete models endpoint", base: "https://proxy.example/tenant/v1/models", resource: "models", want: "https://proxy.example/tenant/v1/models"},
		{name: "derive models from chat endpoint", base: "https://proxy.example/tenant/v1/chat/completions", resource: "models", want: "https://proxy.example/tenant/v1/models"},
		{name: "unversioned complete endpoint", base: "https://proxy.example/models", resource: "models", want: "https://proxy.example/models"},
		{name: "derive unversioned chat endpoint", base: "https://proxy.example/models", resource: "chat/completions", want: "https://proxy.example/chat/completions"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			base, err := normalizeBaseURL(test.base, "")
			if err != nil {
				t.Fatal(err)
			}
			if got := openAIEndpointURL(base, test.resource); got != test.want {
				t.Fatalf("openAIEndpointURL() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestOpenAIModelSearchURLDerivesSiblingCatalog(t *testing.T) {
	tests := []struct {
		base string
		want string
	}{
		{base: "https://api.cloudflare.com/client/v4/accounts/account-id/ai/v1", want: "https://api.cloudflare.com/client/v4/accounts/account-id/ai/models/search?page=2&per_page=100"},
		{base: "https://proxy.example/tenant/v1/models", want: "https://proxy.example/tenant/models/search?page=2&per_page=100"},
		{base: "https://proxy.example/tenant/models/search", want: "https://proxy.example/tenant/models/search?page=2&per_page=100"},
	}
	for _, test := range tests {
		base, err := normalizeBaseURL(test.base, "")
		if err != nil {
			t.Fatal(err)
		}
		if got := openAIModelSearchURL(base, 2, 100); got != test.want {
			t.Fatalf("openAIModelSearchURL(%q) = %q, want %q", test.base, got, test.want)
		}
	}
}

func TestProbeAccountEndpointURLAcceptsCommonBaseForms(t *testing.T) {
	tests := []struct {
		name string
		base string
		spec probeAccountSpec
		want string
	}{
		{name: "DeepSeek root balance", base: "https://api.deepseek.com", spec: probeAccountSpec{Path: "/user/balance", RootPath: true}, want: "https://api.deepseek.com/user/balance"},
		{name: "DeepSeek versioned balance", base: "https://api.deepseek.com/v1", spec: probeAccountSpec{Path: "/user/balance", RootPath: true}, want: "https://api.deepseek.com/user/balance"},
		{name: "Kimi versioned balance", base: "https://api.moonshot.cn/v1", spec: probeAccountSpec{Path: "/users/me/balance"}, want: "https://api.moonshot.cn/v1/users/me/balance"},
		{name: "SiliconFlow complete models base", base: "https://api.siliconflow.cn/v1/models", spec: probeAccountSpec{Path: "/user/info"}, want: "https://api.siliconflow.cn/v1/user/info"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			base, err := normalizeBaseURL(test.base, "")
			if err != nil {
				t.Fatal(err)
			}
			if got := probeAccountURL(base, test.spec); got != test.want {
				t.Fatalf("probeAccountURL() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestProbeProfileMatchesProtocol(t *testing.T) {
	if profile, ok := probeProfileFor("kimi"); !ok || profile.Protocol != ProtocolOpenAI {
		t.Fatalf("kimi profile protocol = %q, want %q", profile.Protocol, ProtocolOpenAI)
	}
	if profile, ok := probeProfileFor("anthropic"); !ok || profile.Protocol != ProtocolAnthropic || profile.Account != nil {
		t.Fatalf("anthropic profile = %#v, want anthropic without account endpoint", profile)
	}
}

func TestProbeAccountPresetNoteCodes(t *testing.T) {
	for id, original := range probeProfiles {
		t.Run(id, func(t *testing.T) {
			profile, ok := probeProfileFor(" " + id + " ")
			if !ok {
				t.Fatalf("missing preset %q", id)
			}
			if original.Account != nil {
				if profile.NoteCode != "" {
					t.Fatalf("unexpected code for a live balance endpoint: %q", profile.NoteCode)
				}
				return
			}

			// No account request should be attempted for these presets.
			result := probeAccount(context.Background(), Provider{}, profile, nil)
			data, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			var account map[string]any
			if err := json.Unmarshal(data, &account); err != nil {
				t.Fatal(err)
			}
			if account["supported"] != false || account["note_code"] != "balance_unavailable."+id || original.Note == "" || account["note"] != original.Note {
				t.Fatalf("missing preset note or code: %s", data)
			}
		})
	}
	if profile, ok := probeProfileFor("unrecognized"); ok || profile.NoteCode != "" {
		t.Fatal("an unknown preset was assigned a gateway note code")
	}
}

func TestOpenAIDiscoveryParsesCompatibleResponseShapes(t *testing.T) {
	tests := []struct {
		name      string
		body      string
		wantShape string
		wantIDs   []string
	}{
		{name: "OpenAI data envelope", body: `{"object":"list","data":[{"id":"gpt-test"},{"id":"gpt-mini"}]}`, wantShape: "object.data", wantIDs: []string{"gpt-test", "gpt-mini"}},
		{name: "models envelope with aliases", body: `{"models":[{"name":"named-model"},{"model":"model-field"},"string-model"]}`, wantShape: "object.models", wantIDs: []string{"named-model", "model-field", "string-model"}},
		{name: "nested models envelope", body: `{"data":{"models":[{"id":"nested-model"}]}}`, wantShape: "object.data.models", wantIDs: []string{"nested-model"}},
		{name: "bare array", body: `[{"id":"array-model"}]`, wantShape: "array", wantIDs: []string{"array-model"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/models" {
					t.Errorf("discovery request = %s %s", r.Method, r.URL.Path)
				}
				if got := r.Header.Get("Authorization"); got != "Bearer probe-secret" {
					t.Errorf("Authorization = %q", got)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(test.body))
			}))
			defer upstream.Close()

			result, err := NewOpenAIAdapter().Discover(context.Background(), Provider{BaseURL: upstream.URL, APIKey: "probe-secret"}, upstream.Client())
			if err != nil {
				t.Fatal(err)
			}
			if !result.Authoritative {
				t.Fatal("fully valid response was not authoritative")
			}
			if result.Debug.ResponseShape != test.wantShape {
				t.Fatalf("response shape = %q, want %q", result.Debug.ResponseShape, test.wantShape)
			}
			if len(result.Models) != len(test.wantIDs) {
				t.Fatalf("models = %#v, want IDs %#v", result.Models, test.wantIDs)
			}
			for i, want := range test.wantIDs {
				if result.Models[i].ID != want {
					t.Fatalf("model[%d] = %q, want %q", i, result.Models[i].ID, want)
				}
			}
			encoded, err := json.Marshal(result.Models[0])
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(encoded), `"id"`) || strings.Contains(string(encoded), `"ID"`) {
				t.Fatalf("model JSON does not use the lowercase API contract: %s", encoded)
			}
		})
	}
}

func TestOpenAIDiscoveryDoesNotSilentlyAcceptEmptyOrUnknownShapes(t *testing.T) {
	tests := []struct {
		name      string
		body      string
		wantShape string
		wantError string
	}{
		{name: "empty canonical list", body: `{"object":"list","data":[]}`, wantShape: "models-search.object.data", wantError: "empty model list"},
		{name: "unknown object", body: `{"object":"list","items":[{"id":"hidden"}]}`, wantShape: "models-search.object.unknown", wantError: "no data or models array"},
		{name: "invalid data field", body: `{"data":{"items":[]}}`, wantShape: "models-search.object.data", wantError: "field data is not a model array"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(test.body))
			}))
			defer upstream.Close()

			result, err := NewOpenAIAdapter().Discover(context.Background(), Provider{BaseURL: upstream.URL, APIKey: "never-return-this-key"}, upstream.Client())
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("error = %v, want substring %q", err, test.wantError)
			}
			if result.Authoritative {
				t.Fatal("unusable response was authoritative")
			}
			if result.Debug.ResponseShape != test.wantShape {
				t.Fatalf("response shape = %q, want %q", result.Debug.ResponseShape, test.wantShape)
			}
			if strings.Contains(err.Error(), "never-return-this-key") || strings.Contains(result.Debug.RawResponse, "never-return-this-key") {
				t.Fatal("probe credential leaked into discovery diagnostics")
			}
		})
	}
}

func TestOpenAIFilteredDiscoveryPreservesConflictingDuplicateOwners(t *testing.T) {
	for _, paginated := range []bool{false, true} {
		name := "standard catalog"
		if paginated {
			name = "duplicates across pages"
		}
		t.Run(name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !paginated {
					_, _ = w.Write([]byte(`{"data":[{"id":"duplicate","owned_by":"team-a"},{"id":"duplicate","owned_by":"team-b"}]}`))
					return
				}
				if r.URL.Path == "/models" {
					http.NotFound(w, r)
					return
				}
				if r.URL.Query().Get("page") == "1" {
					_, _ = w.Write([]byte(`{"data":[{"id":"duplicate","owned_by":"team-a"}],"result_info":{"page":1,"per_page":1,"total_count":2,"total_pages":2}}`))
				} else {
					_, _ = w.Write([]byte(`{"data":[{"id":"duplicate","owned_by":"team-b"}],"result_info":{"page":2,"per_page":1,"total_count":2,"total_pages":2}}`))
				}
			}))
			defer upstream.Close()
			ctx := context.Background()
			store := testStore(t)
			provider, err := store.CreateProvider(ctx, ProviderInput{Name: "filtered", Protocol: ProtocolOpenAI, BaseURL: upstream.URL, ModelOwner: stringPointer("team-a")})
			if err != nil {
				t.Fatal(err)
			}
			result, err := NewOpenAIAdapter().Discover(ctx, provider, upstream.Client())
			if err != nil || len(result.Models) != 2 {
				t.Fatalf("filtered adapter hid raw duplicates: %+v %v", result.Models, err)
			}
			if err = store.ApplyDiscovery(ctx, provider, result, "manual", time.Now(), nil); err == nil || !strings.Contains(err.Error(), "conflicting owners") {
				t.Fatalf("duplicate ownership did not fail closed: %v", err)
			}
			models, err := store.ListProviderModels(ctx, provider.ID)
			if err != nil || len(models) != 0 {
				t.Fatalf("conflicting duplicate created a model: %+v %v", models, err)
			}
			provider.ModelOwner = ""
			result, err = NewOpenAIAdapter().Discover(ctx, provider, upstream.Client())
			if err != nil || len(result.Models) != 1 {
				t.Fatalf("unfiltered duplicate handling changed: %+v %v", result.Models, err)
			}
		})
	}
}

func TestOpenAIDiscoveryFallsBackToCloudflareSearchAndPaginates(t *testing.T) {
	const secret = "cloudflare-token-must-not-leak"
	requests := make([]string, 0, 3)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.URL.RequestURI())
		if got := r.Header.Get("Authorization"); got != "Bearer "+secret {
			t.Errorf("Authorization = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/client/v4/accounts/test-account/ai/v1/models":
			http.NotFound(w, r)
		case r.URL.Path == "/client/v4/accounts/test-account/ai/models/search" && r.URL.Query().Get("page") == "1":
			_, _ = w.Write([]byte(`{"success":true,"result":[{"id":"catalog-uuid-1","name":"@cf/meta/model-one"},{"id":"catalog-uuid-2","name":"@cf/meta/model-two"}],"result_info":{"page":1,"per_page":2,"total_count":3}}`))
		case r.URL.Path == "/client/v4/accounts/test-account/ai/models/search" && r.URL.Query().Get("page") == "2":
			_, _ = w.Write([]byte(`{"success":true,"result":[{"id":"catalog-uuid-3","name":"@cf/meta/model-three"}],"result_info":{"page":2,"per_page":2,"total_count":3}}`))
		default:
			t.Errorf("unexpected discovery request: %s", r.URL.RequestURI())
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	base := upstream.URL + "/client/v4/accounts/test-account/ai/v1"
	result, err := NewOpenAIAdapter().Discover(context.Background(), Provider{BaseURL: base, APIKey: secret}, upstream.Client())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"@cf/meta/model-one", "@cf/meta/model-two", "@cf/meta/model-three"}
	if !result.Authoritative || result.Debug.PageCount != 2 || len(result.Models) != len(want) {
		t.Fatalf("unexpected Cloudflare discovery result: %#v", result)
	}
	for i, model := range result.Models {
		if model.ID != want[i] {
			t.Fatalf("model[%d] = %q, want %q", i, model.ID, want[i])
		}
	}
	if result.Debug.ResponseShape != "models-search.object.result" || !strings.HasSuffix(result.Debug.FallbackFrom, "/ai/v1/models") {
		t.Fatalf("fallback diagnostics are incomplete: %#v", result.Debug)
	}
	if strings.Contains(result.Debug.RawResponse, secret) || len(requests) != 3 {
		t.Fatalf("unsafe or incomplete fallback requests: requests=%#v debug=%#v", requests, result.Debug)
	}
}

func TestOpenAIDiscoveryIncompleteSearchPaginationIsNotAuthoritative(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/v1/models") {
			http.NotFound(w, r)
			return
		}
		switch r.URL.Query().Get("page") {
		case "1":
			_, _ = w.Write([]byte(`{"success":true,"result":[{"name":"@cf/model-one"},{"name":"@cf/model-two"}],"result_info":{"page":1,"per_page":2,"total_count":3,"total_pages":2}}`))
		case "2":
			_, _ = w.Write([]byte(`{"success":true,"result":[],"result_info":{"page":2,"per_page":2,"total_count":3,"total_pages":2}}`))
		default:
			t.Fatalf("unexpected search page %q", r.URL.Query().Get("page"))
		}
	}))
	defer upstream.Close()

	result, err := NewOpenAIAdapter().Discover(context.Background(), Provider{BaseURL: upstream.URL + "/ai/v1", APIKey: "secret"}, upstream.Client())
	if err != nil {
		t.Fatal(err)
	}
	if result.Authoritative || len(result.Models) != 2 || result.Debug.PageCount != 2 {
		t.Fatalf("incomplete pagination was treated as authoritative: %#v", result)
	}
}

func TestOpenAIResultEnvelopeUsesIDOutsideCloudflareCatalog(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"result":[{"id":"gpt-4o","name":"GPT 4o"}]}`))
	}))
	defer upstream.Close()

	result, err := NewOpenAIAdapter().Discover(context.Background(), Provider{BaseURL: upstream.URL, APIKey: "secret"}, upstream.Client())
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Models) != 1 || result.Models[0].ID != "gpt-4o" {
		t.Fatalf("generic result envelope used a display name: %#v", result.Models)
	}
}

func TestOpenAIDiscoveryDoesNotFallbackForAuthOrRateLimitFailures(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests, http.StatusBadGateway} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			requests := 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests++
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"error":"not a missing endpoint"}`))
			}))
			defer upstream.Close()

			result, err := NewOpenAIAdapter().Discover(context.Background(), Provider{BaseURL: upstream.URL + "/v1", APIKey: "secret"}, upstream.Client())
			if err == nil || result.HTTPStatus != status || requests != 1 {
				t.Fatalf("status=%d requests=%d result=%#v err=%v", status, requests, result, err)
			}
		})
	}
}

func TestOpenAIDiscoveryKeepsSanitizedNon2xxDebug(t *testing.T) {
	const secret = "non-2xx-secret"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Request-ID", "failed-request-123")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"bad key ` + secret + `"}}`))
	}))
	defer upstream.Close()

	result, err := NewOpenAIAdapter().Discover(context.Background(), Provider{BaseURL: upstream.URL, APIKey: secret}, upstream.Client())
	if err == nil || !strings.Contains(err.Error(), "HTTP 401") {
		t.Fatalf("discovery error = %v, want explicit HTTP 401", err)
	}
	if result.HTTPStatus != http.StatusUnauthorized || result.Debug.RawResponse == "" || result.Debug.ResponseHeaders["X-Request-ID"] != "failed-request-123" {
		t.Fatalf("non-2xx diagnostics are incomplete: %#v", result)
	}
	if strings.Contains(result.Debug.RawResponse, secret) || !strings.Contains(result.Debug.RawResponse, "[REDACTED]") {
		t.Fatalf("non-2xx raw response was not redacted: %q", result.Debug.RawResponse)
	}
}

func TestAdminProbeReturnsModelIDsAndSanitizedDebug(t *testing.T) {
	const secret = "probe-secret-must-not-leak"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" {
			t.Errorf("probe path = %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-ID", "request-for-debug")
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"deepseek-chat"}],"echo":"` + secret + `"}`))
	}))
	defer upstream.Close()

	server := testServer(t, testStore(t))
	body, _ := json.Marshal(probeInput{BaseURL: upstream.URL, APIKey: secret, Protocol: ProtocolOpenAI})
	request := httptest.NewRequest(http.MethodPost, "/admin/api/tools/probe", strings.NewReader(string(body)))
	response := httptest.NewRecorder()
	server.adminProbe(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("probe status = %d, body=%s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), secret) {
		t.Fatalf("probe response leaked API key: %s", response.Body.String())
	}
	var envelope struct {
		CredentialsPersisted bool `json:"credentials_persisted"`
		Attempts             []struct {
			Protocol     string   `json:"protocol"`
			Success      bool     `json:"success"`
			ModelCount   int      `json:"model_count"`
			Models       []string `json:"models"`
			ModelDetails []struct {
				ID       string          `json:"id"`
				Metadata json.RawMessage `json:"metadata"`
			} `json:"model_details"`
			Debug DiscoveryDebug `json:"debug"`
		} `json:"attempts"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.CredentialsPersisted || len(envelope.Attempts) != 1 {
		t.Fatalf("unexpected probe envelope: %#v", envelope)
	}
	attempt := envelope.Attempts[0]
	if !attempt.Success || attempt.Protocol != ProtocolOpenAI || attempt.ModelCount != 1 || len(attempt.Models) != 1 || attempt.Models[0] != "deepseek-chat" {
		t.Fatalf("unexpected probe attempt: %#v", attempt)
	}
	if attempt.Debug.ResponseShape != "object.data" || !strings.HasSuffix(attempt.Debug.URL, "/models") {
		t.Fatalf("missing endpoint/shape diagnostics: %#v", attempt.Debug)
	}
	if attempt.Debug.Headers["Authorization"] != "Bearer [REDACTED]" || attempt.Debug.ResponseHeaders["X-Request-ID"] != "request-for-debug" {
		t.Fatalf("missing sanitized header diagnostics: %#v", attempt.Debug)
	}
	if !strings.Contains(attempt.Debug.RawResponse, "[REDACTED]") {
		t.Fatalf("raw response was not safely redacted: %q", attempt.Debug.RawResponse)
	}
	if len(attempt.ModelDetails) != 1 || attempt.ModelDetails[0].ID != "deepseek-chat" || strings.Contains(string(attempt.ModelDetails[0].Metadata), secret) {
		t.Fatalf("model details are missing or not sanitized: %#v", attempt.ModelDetails)
	}
}

func TestAdminProbeReportsWhetherRequestedManualModelWasDiscovered(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"requested-model"},{"id":"another-model"}]}`))
	}))
	defer upstream.Close()

	server := testServer(t, testStore(t))
	body, _ := json.Marshal(probeInput{
		BaseURL:  upstream.URL + "/v1",
		APIKey:   "temporary-secret",
		Protocol: ProtocolOpenAI,
		Model:    "requested-model",
	})
	request := httptest.NewRequest(http.MethodPost, "/admin/api/tools/probe", strings.NewReader(string(body)))
	response := httptest.NewRecorder()
	server.adminProbe(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("probe status=%d body=%s", response.Code, response.Body.String())
	}
	var envelope struct {
		Attempts []struct {
			RequestedModel      string `json:"requested_model"`
			RequestedModelFound bool   `json:"requested_model_found"`
		} `json:"attempts"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if len(envelope.Attempts) != 1 || envelope.Attempts[0].RequestedModel != "requested-model" || !envelope.Attempts[0].RequestedModelFound {
		t.Fatalf("unexpected requested-model probe result: %#v", envelope)
	}
}

func TestAdminProbeReturnsProviderAccountAndModelDetails(t *testing.T) {
	const secret = "kimi-probe-secret"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+secret {
			t.Errorf("Authorization = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"moonshot-v1","owned_by":"moonshot","context_length":131072}]}`))
		case "/v1/users/me/balance":
			_, _ = w.Write([]byte(`{"code":0,"data":{"available_balance":49.58894,"voucher_balance":46.58893,"cash_balance":3.00001},"status":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	server := testServer(t, testStore(t))
	body, _ := json.Marshal(probeInput{BaseURL: upstream.URL + "/v1", APIKey: secret, Protocol: ProtocolOpenAI, PresetID: "kimi"})
	request := httptest.NewRequest(http.MethodPost, "/admin/api/tools/probe", strings.NewReader(string(body)))
	response := httptest.NewRecorder()
	server.adminProbe(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("probe status = %d, body=%s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), secret) {
		t.Fatalf("probe response leaked API key: %s", response.Body.String())
	}
	var envelope struct {
		Attempts []struct {
			Success      bool               `json:"success"`
			Models       []string           `json:"models"`
			ModelDetails []DiscoveredModel  `json:"model_details"`
			Account      probeAccountResult `json:"account"`
		} `json:"attempts"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if len(envelope.Attempts) != 1 {
		t.Fatalf("attempt count = %d, want 1", len(envelope.Attempts))
	}
	attempt := envelope.Attempts[0]
	if !attempt.Success || len(attempt.Models) != 1 || len(attempt.ModelDetails) != 1 || attempt.ModelDetails[0].ID != "moonshot-v1" {
		t.Fatalf("model discovery details are incomplete: %#v", attempt)
	}
	if !attempt.Account.Supported || !attempt.Account.Success || attempt.Account.HTTPStatus != http.StatusOK {
		t.Fatalf("account probe failed: %#v", attempt.Account)
	}
	if strings.Contains(response.Body.String(), `"note_code"`) {
		t.Fatal("a supported account response included a preset note code")
	}
	data, ok := attempt.Account.Data.(map[string]any)
	if !ok || data["code"] != float64(0) {
		t.Fatalf("unexpected account data: %#v", attempt.Account.Data)
	}
}

func TestAdminProbeCancellationStopsBeforeAccountProbe(t *testing.T) {
	modelStarted := make(chan struct{})
	modelCancelled := make(chan struct{})
	accountCalled := make(chan struct{}, 1)
	var cancelOnce sync.Once
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			close(modelStarted)
			<-r.Context().Done()
			cancelOnce.Do(func() { close(modelCancelled) })
		case "/v1/users/me/balance":
			accountCalled <- struct{}{}
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	server := testServer(t, testStore(t))
	body, _ := json.Marshal(probeInput{
		BaseURL:  upstream.URL + "/v1",
		APIKey:   "temporary-secret",
		Protocol: ProtocolOpenAI,
		PresetID: "kimi",
	})
	ctx, cancel := context.WithCancel(context.Background())
	request := httptest.NewRequest(http.MethodPost, "/admin/api/tools/probe", strings.NewReader(string(body))).WithContext(ctx)
	done := make(chan struct{})
	go func() {
		server.adminProbe(httptest.NewRecorder(), request)
		close(done)
	}()
	select {
	case <-modelStarted:
	case <-time.After(time.Second):
		t.Fatal("model probe did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cancelled admin probe did not return promptly")
	}
	select {
	case <-modelCancelled:
	case <-time.After(time.Second):
		t.Fatal("upstream model request did not receive cancellation")
	}
	select {
	case <-accountCalled:
		t.Fatal("account probe started after model discovery was cancelled")
	default:
	}
}

func TestAdminProbeHTTP200EmptyListIsExplicitFailure(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[]}`))
	}))
	defer upstream.Close()

	server := testServer(t, testStore(t))
	body, _ := json.Marshal(probeInput{BaseURL: upstream.URL, APIKey: "empty-list-secret", Protocol: ProtocolOpenAI})
	request := httptest.NewRequest(http.MethodPost, "/admin/api/tools/probe", strings.NewReader(string(body)))
	response := httptest.NewRecorder()
	server.adminProbe(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("probe endpoint status = %d, want 200; body=%s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), "empty-list-secret") {
		t.Fatalf("probe response leaked API key: %s", response.Body.String())
	}
	var envelope struct {
		Attempts []struct {
			Success    bool           `json:"success"`
			HTTPStatus int            `json:"http_status"`
			ModelCount int            `json:"model_count"`
			Models     []string       `json:"models"`
			Error      string         `json:"error"`
			Debug      DiscoveryDebug `json:"debug"`
		} `json:"attempts"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if len(envelope.Attempts) != 1 {
		t.Fatalf("attempt count = %d, want 1", len(envelope.Attempts))
	}
	attempt := envelope.Attempts[0]
	if attempt.Success || attempt.HTTPStatus != http.StatusOK || attempt.ModelCount != 0 || len(attempt.Models) != 0 {
		t.Fatalf("empty model response was not an explicit failed attempt: %#v", attempt)
	}
	if !strings.Contains(attempt.Error, "empty model list") || attempt.Debug.ResponseShape != "models-search.object.data" || attempt.Debug.RawResponse == "" {
		t.Fatalf("empty model failure lacks useful sanitized diagnostics: %#v", attempt)
	}
}

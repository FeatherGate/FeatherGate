package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCreateProviderWithModelPersistsManualModelAtomically(t *testing.T) {
	store := testStore(t)
	provider, err := store.CreateProviderWithModel(context.Background(), ProviderInput{
		Name:     "Cloudflare Workers AI",
		Protocol: ProtocolOpenAI,
		BaseURL:  "https://api.cloudflare.com/client/v4/accounts/test/ai/v1",
		APIKey:   "secret",
	}, "  @cf/meta/llama-test  ")
	if err != nil {
		t.Fatal(err)
	}
	models, err := store.ListProviderModels(context.Background(), provider.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || models[0].UpstreamModel != "@cf/meta/llama-test" || models[0].Source != "manual" || models[0].ManagedBySync {
		t.Fatalf("unexpected manual model: %#v", models)
	}
}

func TestCreateProviderWithInvalidManualModelRollsBackProvider(t *testing.T) {
	store := testStore(t)
	_, err := store.CreateProviderWithModel(context.Background(), ProviderInput{
		Name:     "must roll back",
		Protocol: ProtocolOpenAI,
		BaseURL:  "https://example.com/v1",
		APIKey:   "secret",
	}, strings.Repeat("m", 301))
	if err == nil {
		t.Fatal("overlong manual model was accepted")
	}
	providers, listErr := store.ListProviders(context.Background())
	if listErr != nil {
		t.Fatal(listErr)
	}
	if len(providers) != 0 {
		t.Fatalf("provider survived a failed atomic create: %#v", providers)
	}
}

func TestCreateOfficialDeepSeekProviderWithInitialModelAppliesKnownDefaults(t *testing.T) {
	store := testStore(t)
	provider, err := store.CreateProviderWithModel(context.Background(), ProviderInput{
		Name:     "DeepSeek",
		Protocol: ProtocolOpenAI,
		BaseURL:  "https://api.deepseek.com/",
	}, "deepseek-v4-pro")
	if err != nil {
		t.Fatal(err)
	}
	models, err := store.ListProviderModels(context.Background(), provider.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 {
		t.Fatalf("models=%#v", models)
	}
	caps := models[0].Capabilities
	if caps.Chat != CapabilitySupported || caps.Streaming != CapabilitySupported || caps.Tools != CapabilitySupported || caps.Reasoning != CapabilitySupported || caps.InputText != CapabilitySupported || caps.InputImage != CapabilityUnsupported || caps.InputAudio != CapabilityUnsupported || caps.OutputText != CapabilitySupported {
		t.Fatalf("unexpected initial DeepSeek defaults: %#v", caps)
	}
}

func TestAdminProviderCreateAcceptsInitialManualModel(t *testing.T) {
	const secret = "initial-provider-secret"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid for discovery only"}`))
	}))
	defer upstream.Close()

	store := testStore(t)
	server := testServer(t, store)
	body, _ := json.Marshal(map[string]any{
		"name":      "manual provider",
		"protocol":  ProtocolOpenAI,
		"base_url":  upstream.URL + "/v1",
		"api_key":   secret,
		"model":     "manual-chat-model",
		"auto_sync": false,
	})
	request := httptest.NewRequest(http.MethodPost, "/admin/api/providers", strings.NewReader(string(body)))
	response := httptest.NewRecorder()
	server.adminProvidersCreate(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), secret) {
		t.Fatalf("provider create leaked API key: %s", response.Body.String())
	}
	providers, err := store.ListProviders(context.Background())
	if err != nil || len(providers) != 1 {
		t.Fatalf("providers=%#v err=%v", providers, err)
	}
	models, err := store.ListProviderModels(context.Background(), providers[0].ID)
	if err != nil || len(models) != 1 || models[0].UpstreamModel != "manual-chat-model" || models[0].Source != "manual" {
		t.Fatalf("models=%#v err=%v", models, err)
	}
}

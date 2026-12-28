package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testWAVBase64 = "UklGRg=="
const testPNGBase64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="

func audioChatRequest(t *testing.T) ChatRequest {
	t.Helper()
	raw := []byte(`{"model":"public-model","messages":[{"role":"user","content":[{"type":"text","text":"transcribe"},{"type":"input_audio","input_audio":{"data":"` + testWAVBase64 + `","format":"wav"}}]}]}`)
	req, err := ValidateChatRequest(raw)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func imageChatRequest(t *testing.T, alias bool) ChatRequest {
	t.Helper()
	imagePart := `{"type":"image_url","image_url":{"url":"data:image/png;base64,` + testPNGBase64 + `","detail":"high"}}`
	if alias {
		imagePart = `{"type":"input_image","image_url":"data:image/png;base64,` + testPNGBase64 + `","detail":"high"}`
	}
	raw := []byte(`{"model":"public-model","messages":[{"role":"user","content":[{"type":"text","text":"describe"},` + imagePart + `]}]}`)
	req, err := ValidateChatRequest(raw)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func TestValidateChatRequestAcceptsImageAliasAndRedactsSavedContent(t *testing.T) {
	req := imageChatRequest(t, true)
	if !req.RequiresText || !req.RequiresImage || req.RequiresAudio {
		t.Fatalf("modality requirements were not recorded: %#v", req)
	}
	parts, ok := req.Messages[0].Content.([]ChatContentPart)
	if !ok || len(parts) != 2 || parts[1].Type != "image_url" || parts[1].ImageURL == nil || parts[1].ImageURL.Detail != "high" {
		t.Fatalf("image content was not preserved canonically: %#v", req.Messages[0].Content)
	}
	safe := string(redactedPromptJSON(req))
	if strings.Contains(safe, testPNGBase64) || strings.Contains(safe, "data:image") || !strings.Contains(safe, `"url":"[redacted]"`) || !strings.Contains(safe, `"media_type":"image/png"`) {
		t.Fatalf("saved prompt was not safely redacted: %s", safe)
	}
}

func TestValidateChatRequestRejectsInvalidImage(t *testing.T) {
	tests := []struct {
		name string
		raw  string
	}{
		{"remote URL", `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.invalid/a.png"}}]}]}`},
		{"assistant image", `{"model":"m","messages":[{"role":"assistant","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,` + testPNGBase64 + `"}}]}]}`},
		{"mismatched MIME", `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/jpeg;base64,` + testPNGBase64 + `"}}]}]}`},
		{"bad detail", `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,` + testPNGBase64 + `","detail":"tiny"}}]}]}`},
		{"bad base64", `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,%%%"}}]}]}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := ValidateChatRequest([]byte(test.raw))
			apiErr, ok := err.(*APIError)
			if !ok || apiErr.Code != "invalid_image" {
				t.Fatalf("error=%#v", err)
			}
		})
	}
}

func TestValidateChatRequestAcceptsAudioAndRedactsSavedContent(t *testing.T) {
	req := audioChatRequest(t)
	if !req.RequiresText || !req.RequiresAudio {
		t.Fatalf("modality requirements were not recorded: %#v", req)
	}
	parts, ok := req.Messages[0].Content.([]ChatContentPart)
	if !ok || len(parts) != 2 || parts[1].InputAudio == nil || parts[1].InputAudio.Format != "wav" {
		t.Fatalf("audio content was not preserved canonically: %#v", req.Messages[0].Content)
	}
	safe := string(redactedPromptJSON(req))
	if strings.Contains(safe, testWAVBase64) || !strings.Contains(safe, "[redacted]") || !strings.Contains(safe, `"format":"wav"`) {
		t.Fatalf("saved prompt was not safely redacted: %s", safe)
	}
}

func TestValidateChatRequestRejectsInvalidAudio(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		code string
	}{
		{"assistant audio", `{"model":"m","messages":[{"role":"assistant","content":[{"type":"input_audio","input_audio":{"data":"UklGRg==","format":"wav"}}]}]}`, "invalid_audio"},
		{"bad base64", `{"model":"m","messages":[{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"%%%","format":"wav"}}]}]}`, "invalid_audio"},
		{"bad format", `{"model":"m","messages":[{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"UklGRg==","format":"flac"}}]}]}`, "invalid_audio"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := ValidateChatRequest([]byte(test.raw))
			apiErr, ok := err.(*APIError)
			if !ok || apiErr.Code != test.code {
				t.Fatalf("error=%#v", err)
			}
		})
	}
}

func TestValidateChatRequestAllowsTextOutputAndRejectsAudioOutput(t *testing.T) {
	accepted := `{"model":"m","modalities":["text"],"messages":[{"role":"user","content":"hello"}]}`
	if _, err := ValidateChatRequest([]byte(accepted)); err != nil {
		t.Fatalf("text-only output was rejected: %v", err)
	}
	tests := []string{
		`{"model":"m","modalities":["audio"],"messages":[{"role":"user","content":"hello"}]}`,
		`{"model":"m","modalities":["text","audio"],"messages":[{"role":"user","content":"hello"}]}`,
		`{"model":"m","audio":{"voice":"alloy","format":"wav"},"messages":[{"role":"user","content":"hello"}]}`,
	}
	for _, raw := range tests {
		_, err := ValidateChatRequest([]byte(raw))
		apiErr, ok := err.(*APIError)
		if !ok || apiErr.Code != "unsupported_output_modality" {
			t.Fatalf("request=%s error=%#v", raw, err)
		}
	}
}

func TestAudioAdaptersPreserveOrTranslateWithoutSilentTextFallback(t *testing.T) {
	req := audioChatRequest(t)

	openAIRequest, _, err := NewOpenAIAdapter().BuildChatRequest(context.Background(), Route{
		UpstreamModel: "upstream-model", ProviderBaseURL: "https://example.test/v1", ProviderAPIKey: "secret",
	}, req)
	if err != nil {
		t.Fatal(err)
	}
	openAIBody, _ := io.ReadAll(openAIRequest.Body)
	if !strings.Contains(string(openAIBody), `"type":"input_audio"`) || !strings.Contains(string(openAIBody), testWAVBase64) {
		t.Fatalf("OpenAI body lost audio: %s", openAIBody)
	}

	geminiRequest, _, err := NewGeminiAdapter().BuildChatRequest(context.Background(), Route{
		UpstreamModel: "gemini-test", ProviderBaseURL: "https://generativelanguage.googleapis.com/v1beta", ProviderAPIKey: "secret",
	}, req)
	if err != nil {
		t.Fatal(err)
	}
	geminiBody, _ := io.ReadAll(geminiRequest.Body)
	if !strings.Contains(string(geminiBody), `"inlineData"`) || !strings.Contains(string(geminiBody), `"mimeType":"audio/wav"`) || !strings.Contains(string(geminiBody), testWAVBase64) {
		t.Fatalf("Gemini body did not translate audio inline data: %s", geminiBody)
	}

	_, _, err = NewAnthropicAdapter().BuildChatRequest(context.Background(), Route{
		UpstreamModel: "claude-test", ProviderBaseURL: "https://api.anthropic.com", ProviderAPIKey: "secret",
	}, req)
	if err == nil || !strings.Contains(err.Error(), "non-text") {
		t.Fatalf("Anthropic adapter should explicitly reject audio, got %v", err)
	}
}

func TestImageAdaptersCanonicalizeOrTranslateWithoutSilentTextFallback(t *testing.T) {
	req := imageChatRequest(t, true)

	openAIRequest, _, err := NewOpenAIAdapter().BuildChatRequest(context.Background(), Route{
		UpstreamModel: "upstream-model", ProviderBaseURL: "https://example.test/v1", ProviderAPIKey: "secret",
	}, req)
	if err != nil {
		t.Fatal(err)
	}
	openAIBody, _ := io.ReadAll(openAIRequest.Body)
	if !strings.Contains(string(openAIBody), `"type":"image_url"`) || strings.Contains(string(openAIBody), `"type":"input_image"`) || !strings.Contains(string(openAIBody), testPNGBase64) {
		t.Fatalf("OpenAI body did not preserve canonical image_url: %s", openAIBody)
	}

	anthropicRequest, changes, err := NewAnthropicAdapter().BuildChatRequest(context.Background(), Route{
		UpstreamModel: "claude-test", ProviderBaseURL: "https://api.anthropic.com", ProviderAPIKey: "secret",
	}, req)
	if err != nil {
		t.Fatal(err)
	}
	anthropicBody, _ := io.ReadAll(anthropicRequest.Body)
	if !strings.Contains(string(anthropicBody), `"type":"image"`) || !strings.Contains(string(anthropicBody), `"type":"base64"`) || !strings.Contains(string(anthropicBody), `"media_type":"image/png"`) || !strings.Contains(string(anthropicBody), testPNGBase64) {
		t.Fatalf("Anthropic body did not translate image source: %s", anthropicBody)
	}
	if !strings.Contains(strings.Join(changes, ","), "image_url.detail:ignored_by_anthropic") {
		t.Fatalf("Anthropic detail change was not recorded: %#v", changes)
	}

	geminiRequest, changes, err := NewGeminiAdapter().BuildChatRequest(context.Background(), Route{
		UpstreamModel: "gemini-test", ProviderBaseURL: "https://generativelanguage.googleapis.com/v1beta", ProviderAPIKey: "secret",
	}, req)
	if err != nil {
		t.Fatal(err)
	}
	geminiBody, _ := io.ReadAll(geminiRequest.Body)
	if !strings.Contains(string(geminiBody), `"inlineData"`) || !strings.Contains(string(geminiBody), `"mimeType":"image/png"`) || !strings.Contains(string(geminiBody), testPNGBase64) {
		t.Fatalf("Gemini body did not translate image inline data: %s", geminiBody)
	}
	if !strings.Contains(strings.Join(changes, ","), "image_url.detail:ignored_by_gemini") {
		t.Fatalf("Gemini detail change was not recorded: %#v", changes)
	}
}

func TestStreamFallbackIsLimitedToMultimodalTransportFailures(t *testing.T) {
	t.Run("text transport failure", func(t *testing.T) {
		var nonStreamCalls atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var input struct {
				Stream bool `json:"stream"`
			}
			_ = json.NewDecoder(r.Body).Decode(&input)
			if !input.Stream {
				nonStreamCalls.Add(1)
			}
			hijacker, ok := w.(http.Hijacker)
			if ok {
				connection, _, err := hijacker.Hijack()
				if err == nil {
					_ = connection.Close()
				}
			}
		}))
		t.Cleanup(upstream.Close)

		store := testStore(t)
		server := testServer(t, store)
		body, _ := json.Marshal(playgroundInput{
			TargetType: "temporary", BaseURL: upstream.URL + "/v1", APIKey: "temporary-key", Protocol: ProtocolOpenAI,
			Request: json.RawMessage(`{"model":"text-test","stream":true,"messages":[{"role":"user","content":"hello"}]}`),
		})
		request := httptest.NewRequest(http.MethodPost, "/admin/api/tools/playground", strings.NewReader(string(body)))
		response := httptest.NewRecorder()
		server.adminPlayground(response, request)
		if nonStreamCalls.Load() != 0 || !strings.Contains(response.Body.String(), `"success":false`) {
			t.Fatalf("text failure unexpectedly retried nonstream=%d body=%s", nonStreamCalls.Load(), response.Body.String())
		}
	})

	t.Run("explicit multimodal HTTP error", func(t *testing.T) {
		var calls atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}))
		t.Cleanup(upstream.Close)

		store := testStore(t)
		server := testServer(t, store)
		requestJSON := json.RawMessage(`{"model":"vision-test","stream":true,"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,` + testPNGBase64 + `"}}]}]}`)
		body, _ := json.Marshal(playgroundInput{TargetType: "temporary", BaseURL: upstream.URL + "/v1", APIKey: "temporary-key", Protocol: ProtocolOpenAI, Request: requestJSON})
		request := httptest.NewRequest(http.MethodPost, "/admin/api/tools/playground", strings.NewReader(string(body)))
		response := httptest.NewRecorder()
		server.adminPlayground(response, request)
		if calls.Load() != 1 || !strings.Contains(response.Body.String(), `"success":false`) {
			t.Fatalf("explicit HTTP failure calls=%d body=%s", calls.Load(), response.Body.String())
		}
	})
}

func TestAudioRoutingRequiresConfirmedSupport(t *testing.T) {
	req := audioChatRequest(t)
	base := Route{Enabled: true, Available: true, ProviderStatus: "ready", ProviderAPIKey: "secret", Capabilities: Capabilities{
		Chat: CapabilitySupported, Streaming: CapabilitySupported, Tools: CapabilitySupported, Reasoning: CapabilitySupported,
		InputText: CapabilitySupported, OutputText: CapabilitySupported,
	}}
	unknown := base
	unknown.ID = 1
	unknown.Capabilities.InputAudio = CapabilityUnknown
	unsupported := base
	unsupported.ID = 2
	unsupported.Capabilities.InputAudio = CapabilityUnsupported
	unknownOutput := base
	unknownOutput.ID = 4
	unknownOutput.Capabilities.InputAudio = CapabilitySupported
	unknownOutput.Capabilities.OutputText = CapabilityUnknown
	supported := base
	supported.ID = 3
	supported.Capabilities.InputAudio = CapabilitySupported
	eligible := filterRoutes([]Route{unknown, unsupported, unknownOutput, supported}, req)
	if len(eligible) != 1 || eligible[0].ID != supported.ID {
		t.Fatalf("audio request eligible routes=%#v", eligible)
	}
	if apiErr, ok := noEligibleRoutesError(req).(*APIError); !ok || apiErr.Code != "no_compatible_routes" {
		t.Fatalf("unexpected no-route error: %#v", noEligibleRoutesError(req))
	}
}

func TestMixedImageAudioRoutingRequiresBothConfirmedInputsAndTextOutput(t *testing.T) {
	raw := []byte(`{"model":"public-model","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,` + testPNGBase64 + `"}},{"type":"input_audio","input_audio":{"data":"` + testWAVBase64 + `","format":"wav"}}]}]}`)
	req, err := ValidateChatRequest(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !req.RequiresImage || !req.RequiresAudio {
		t.Fatalf("mixed media requirements were not recorded: %#v", req)
	}
	base := Route{Enabled: true, Available: true, ProviderStatus: "ready", ProviderAPIKey: "secret", Capabilities: Capabilities{
		Chat: CapabilitySupported, InputText: CapabilitySupported, InputImage: CapabilitySupported, InputAudio: CapabilitySupported, OutputText: CapabilitySupported,
	}}
	imageOnly := base
	imageOnly.ID = 1
	imageOnly.Capabilities.InputAudio = CapabilityUnsupported
	audioOnly := base
	audioOnly.ID = 2
	audioOnly.Capabilities.InputImage = CapabilityUnknown
	both := base
	both.ID = 3
	eligible := filterRoutes([]Route{imageOnly, audioOnly, both}, req)
	if len(eligible) != 1 || eligible[0].ID != both.ID {
		t.Fatalf("mixed media request eligible routes=%#v", eligible)
	}
	apiErr, ok := noEligibleRoutesError(req).(*APIError)
	if !ok || apiErr.Code != "no_compatible_routes" || !strings.Contains(apiErr.Message, "image and audio") {
		t.Fatalf("unexpected mixed no-route error: %#v", noEligibleRoutesError(req))
	}
}

func TestProtocolSpecificCapabilityDefaultsAndExplicitMetadata(t *testing.T) {
	anthropic := discoveredCapabilities(ProtocolAnthropic, json.RawMessage(`{"capabilities":{"tools":true}}`), unknownCapabilities())
	if anthropic.Chat != CapabilitySupported || anthropic.Streaming != CapabilitySupported || anthropic.InputText != CapabilitySupported || anthropic.InputImage != CapabilityUnknown || anthropic.OutputText != CapabilitySupported || anthropic.InputAudio != CapabilityUnsupported || anthropic.Tools != CapabilitySupported {
		t.Fatalf("unexpected Anthropic defaults: %#v", anthropic)
	}
	openAI := discoveredCapabilities(ProtocolOpenAI, json.RawMessage(`{
		"input_modalities":["text","image","audio"],
		"output_modalities":["text"],
		"supported_parameters":["stream","tools","reasoning_effort"],
		"supports_image_input":false,
		"supports_audio_input":false
	}`), unknownCapabilities())
	if openAI.InputText != CapabilitySupported || openAI.InputImage != CapabilityUnsupported || openAI.InputAudio != CapabilityUnsupported || openAI.OutputText != CapabilitySupported || openAI.Streaming != CapabilitySupported || openAI.Tools != CapabilitySupported || openAI.Reasoning != CapabilitySupported {
		t.Fatalf("explicit capability metadata was not applied conservatively: %#v", openAI)
	}
}

func TestOfficialDeepSeekProviderDefaultsFillMinimalCatalogMetadata(t *testing.T) {
	provider := Provider{Protocol: ProtocolOpenAI, BaseURL: "https://api.deepseek.com"}
	minimal := json.RawMessage(`{"id":"deepseek-v4-flash","object":"model","owned_by":"deepseek"}`)
	caps := discoveredProviderCapabilities(provider, "deepseek-v4-flash", minimal, unknownCapabilities())
	if caps.Chat != CapabilitySupported || caps.Streaming != CapabilitySupported || caps.Tools != CapabilitySupported || caps.Reasoning != CapabilitySupported || caps.InputText != CapabilitySupported || caps.InputImage != CapabilityUnsupported || caps.InputAudio != CapabilityUnsupported || caps.OutputText != CapabilitySupported {
		t.Fatalf("unexpected official DeepSeek defaults: %#v", caps)
	}

	vision := discoveredProviderCapabilities(provider, "deepseek-v4-flash-vision-exp", json.RawMessage(`{"id":"deepseek-v4-flash-vision-exp","object":"model","owned_by":"deepseek"}`), unknownCapabilities())
	if vision.Chat != CapabilitySupported || vision.Streaming != CapabilitySupported || vision.InputText != CapabilitySupported || vision.InputImage != CapabilitySupported || vision.InputAudio != CapabilityUnsupported || vision.OutputText != CapabilitySupported || vision.Tools != CapabilityUnknown || vision.Reasoning != CapabilityUnknown {
		t.Fatalf("unexpected experimental DeepSeek defaults: %#v", vision)
	}

	thirdParty := discoveredProviderCapabilities(Provider{Protocol: ProtocolOpenAI, BaseURL: "https://example.test/v1"}, "deepseek-v4-flash", minimal, unknownCapabilities())
	if thirdParty.Chat != CapabilityUnknown || thirdParty.InputText != CapabilityUnknown || thirdParty.InputImage != CapabilityUnknown || thirdParty.OutputText != CapabilityUnknown {
		t.Fatalf("third-party OpenAI-compatible provider was guessed as official DeepSeek: %#v", thirdParty)
	}

	unknownFuture := discoveredProviderCapabilities(provider, "deepseek-v4-embedding", json.RawMessage(`{"id":"deepseek-v4-embedding"}`), unknownCapabilities())
	if unknownFuture.Chat != CapabilityUnknown || unknownFuture.Streaming != CapabilityUnknown || unknownFuture.InputText != CapabilityUnknown || unknownFuture.InputImage != CapabilityUnknown || unknownFuture.InputAudio != CapabilityUnknown || unknownFuture.OutputText != CapabilityUnknown {
		t.Fatalf("unknown future DeepSeek model was guessed from its prefix: %#v", unknownFuture)
	}

	explicitUnsupported := discoveredProviderCapabilities(provider, "deepseek-v4-flash", json.RawMessage(`{"supports_chat":false,"supports_streaming":false,"supports_tools":false,"supports_reasoning":false,"supports_text_input":false,"supports_image_input":true,"supports_audio_input":true,"supports_text_output":false}`), unknownCapabilities())
	if explicitUnsupported.Chat != CapabilityUnsupported || explicitUnsupported.Streaming != CapabilityUnsupported || explicitUnsupported.Tools != CapabilityUnsupported || explicitUnsupported.Reasoning != CapabilityUnsupported || explicitUnsupported.InputText != CapabilityUnsupported || explicitUnsupported.InputImage != CapabilitySupported || explicitUnsupported.InputAudio != CapabilitySupported || explicitUnsupported.OutputText != CapabilityUnsupported {
		t.Fatalf("provider defaults overwrote explicit upstream metadata: %#v", explicitUnsupported)
	}
}

func TestDiscoveryDefaultsAndRouteCapabilityOverrides(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	provider, err := store.CreateProvider(ctx, ProviderInput{Name: "multimodal", Protocol: ProtocolOpenAI, BaseURL: "https://example.test/v1", APIKey: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	apply := func(audio string) {
		metadata, _ := json.Marshal(map[string]any{
			"id":                          "model",
			"input_modalities":            []string{"text", "image", "audio"},
			"output_modalities":           []string{"text"},
			"supported_parameters":        []string{"stream", "tools", "reasoning_effort"},
			"supported_reasoning_efforts": []string{"low", "high"},
			"reasoning_effort_map":        map[string]string{"high": "max"},
			"supports_audio_input":        audio,
		})
		result := DiscoveryResult{Authoritative: true, HTTPStatus: 200, Models: []DiscoveredModel{{
			ID: "model", Metadata: metadata, Capabilities: Capabilities{Chat: CapabilitySupported},
		}}}
		if err := store.ApplyDiscovery(ctx, provider, result, "test", time.Now(), nil); err != nil {
			t.Fatal(err)
		}
	}
	apply(CapabilitySupported)
	models, err := store.ListProviderModels(ctx, provider.ID)
	if err != nil || len(models) != 1 {
		t.Fatalf("models=%#v err=%v", models, err)
	}
	route, err := store.CreateRoute(ctx, RouteInput{
		ProviderModelID: models[0].ID, Alias: "audio-model", Enabled: true, CostType: "free",
		CapabilityOverrides: &CapabilityOverrides{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if route.Capabilities.InputImage != CapabilitySupported || route.MetadataSources.InputImage != "upstream" || route.Capabilities.InputAudio != CapabilitySupported || route.MetadataSources.InputAudio != "upstream" || route.ReasoningEffortMap["high"] != "max" {
		t.Fatalf("route did not inherit discovery defaults: %#v", route)
	}

	manualUnsupported := CapabilityUnsupported
	route, err = store.UpdateRoute(ctx, route.ID, RouteInput{
		ProviderModelID: route.ProviderModelID, Alias: route.Alias, Enabled: true, CostType: route.CostType,
		CapabilityOverrides: &CapabilityOverrides{InputImage: &manualUnsupported, InputAudio: &manualUnsupported},
	})
	if err != nil {
		t.Fatal(err)
	}
	if route.Capabilities.InputImage != CapabilityUnsupported || route.MetadataSources.InputImage != "manual" || route.Capabilities.InputAudio != CapabilityUnsupported || route.MetadataSources.InputAudio != "manual" {
		t.Fatalf("manual capability override was not applied: %#v", route)
	}

	apply(CapabilitySupported)
	route, err = store.Route(ctx, route.ID)
	if err != nil || route.Capabilities.InputImage != CapabilityUnsupported || route.Capabilities.InputAudio != CapabilityUnsupported {
		t.Fatalf("discovery overwrote manual override: %#v err=%v", route, err)
	}
	route, err = store.UpdateRoute(ctx, route.ID, RouteInput{
		ProviderModelID: route.ProviderModelID, Alias: route.Alias, Enabled: true, CostType: route.CostType,
		CapabilityOverrides: &CapabilityOverrides{},
	})
	if err != nil || route.Capabilities.InputImage != CapabilitySupported || route.MetadataSources.InputImage != "upstream" || route.Capabilities.InputAudio != CapabilitySupported || route.MetadataSources.InputAudio != "upstream" {
		t.Fatalf("reset to upstream defaults failed: %#v err=%v", route, err)
	}
}

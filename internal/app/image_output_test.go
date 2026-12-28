package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func generatedImageFixture(withUsage bool) string {
	usage := ""
	if withUsage {
		usage = `,"usage":{"prompt_tokens":8,"completion_tokens":1300,"total_tokens":1308}`
	}
	return `{"id":"image","choices":[{"index":0,"message":{"role":"assistant","content":null,"images":[{"type":"image_url","image_url":{"url":"data:image/png;base64,` + testPNGBase64 + `"}}]},"finish_reason":"stop"}]` + usage + `}`
}

func seedImageGateway(t *testing.T, store *Store, url string) DownstreamKey {
	t.Helper()
	key, group := seedGateway(t, store, url+"/one/v1", url+"/two/v1")
	routes, err := store.GroupRoutes(context.Background(), group.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range routes {
		route.Capabilities.OutputImage = CapabilitySupported
		_, err = store.UpdateRoute(context.Background(), route.ID, RouteInput{ProviderModelID: route.ProviderModelID, Alias: route.Alias, Enabled: true, PublicVisible: true, CostType: "unknown", Capabilities: route.Capabilities})
		if err != nil {
			t.Fatal(err)
		}
	}
	return key
}

func TestImageRequestValidationAndAliases(t *testing.T) {
	request, err := validateImageGenerationRequest([]byte(`{"model":"gemini-3.1-flash-image","prompt":"Blue circle","n":1,"response_format":"b64_json","size":"1536x1024"}`))
	if err != nil || !request.RequiresImageOutput || request.Stream || !strings.Contains(string(request.Raw["image_config"]), `"3:2"`) {
		t.Fatalf("unexpected request %#v err=%v", request, err)
	}
	for _, raw := range []string{
		`{"model":"m","prompt":"p","n":2}`,
		`{"model":"m","prompt":"p","response_format":"url"}`,
		`{"model":"m","prompt":"p","input_references":[]}`,
		`{"model":"m","prompt":"p","stream":true}`,
		`{"model":"m","prompt":"p","size":"invalid"}`,
		`{"model":"m","prompt":"p","quality":"high"}`,
		`{"model":"m","prompt":""}`,
	} {
		if _, err := validateImageGenerationRequest([]byte(raw)); err == nil {
			t.Fatalf("accepted unsupported image request %s", raw)
		}
	}
	for _, field := range []string{"modalities", "output_modalities", "response_modalities"} {
		raw := `{"model":"m","` + field + `":["IMAGE","text"],"messages":[{"role":"user","content":"draw"}]}`
		req, err := ValidateChatRequest([]byte(raw))
		if err != nil || !req.RequiresImageOutput || !req.RequiresTextOutput || !strings.Contains(string(req.Raw["modalities"]), `"image"`) {
			t.Fatalf("alias=%s err=%v", field, err)
		}
		if _, ok := req.Raw["response_modalities"]; ok {
			t.Fatal("alias was not normalized")
		}
	}
	for _, extra := range []string{
		`"stream":true,`,
		`"output_modalities":["text"],`,
		`"tools":[{"type":"function"}],`,
		`"image_config":{"image_size":"8K"},`,
	} {
		raw := `{"model":"m","modalities":["image"],` + extra + `"messages":[{"role":"user","content":"draw"}]}`
		if _, err := ValidateChatRequest([]byte(raw)); err == nil {
			t.Fatalf("accepted invalid image chat %s", raw)
		}
	}
}

func TestImageOutputRoutingNeverFallsBackToTextOrNative(t *testing.T) {
	req, err := validateImageGenerationRequest([]byte(`{"model":"m","prompt":"draw"}`))
	if err != nil {
		t.Fatal(err)
	}
	base := Route{ID: 1, Enabled: true, Available: true, ProviderStatus: "ready", ProviderAPIKey: "fake", ProviderProtocol: ProtocolOpenAI, Capabilities: Capabilities{Chat: CapabilitySupported, InputText: CapabilitySupported, OutputText: CapabilityUnsupported, OutputImage: CapabilitySupported}}
	unknown, text, native := base, base, base
	unknown.ID, unknown.Capabilities.OutputImage = 2, CapabilityUnknown
	text.ID, text.Capabilities.OutputImage = 3, CapabilityUnsupported
	native.ID, native.ProviderProtocol = 4, ProtocolGemini
	actual := filterRoutes([]Route{unknown, text, native, base}, req)
	if len(actual) != 1 || actual[0].ID != 1 {
		t.Fatalf("image eligible routes=%#v", actual)
	}
	base.Capabilities.Chat = CapabilityUnsupported
	if len(filterRoutes([]Route{base}, req)) != 0 {
		t.Fatal("dedicated image-only upstream was sent to chat completions")
	}
	base.Capabilities.Chat = CapabilitySupported
	req.RequiresTextOutput = true
	if len(filterRoutes([]Route{base}, req)) != 0 {
		t.Fatal("mixed output request selected an explicitly text-unsupported route")
	}
}

func TestImageModelDiscoverySelectsOMPImageRunner(t *testing.T) {
	store := testStore(t)
	key := seedImageGateway(t, store, "https://example.invalid")
	server := testServer(t, store)
	w := request(server.Handler(), "GET", "/v1/models", server.cfg.APIHost, key.DisplayPrefix, nil)
	var result struct {
		Data []struct {
			ID               string   `json:"id"`
			OutputModalities []string `json:"output_modalities"`
		} `json:"data"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil {
		t.Fatalf("model discovery failed status=%d", w.Code)
	}
	for _, item := range result.Data {
		if item.ID == "general-chat" {
			if len(item.OutputModalities) != 1 || item.OutputModalities[0] != "image" {
				t.Fatalf("OMP would not choose its image runner: %#v", item)
			}
			return
		}
	}
	t.Fatal("image-capable group was not published")
}

func TestImageGenerationAPIValidatesImagesBeforeFallbackAndPreservesAccounting(t *testing.T) {
	for _, first := range []string{
		`{"choices":[{"message":{"content":"no image"},"finish_reason":"stop"}]}`,
		`{"choices":[{"message":{"images":[{"image_url":{"url":"https://example.invalid/image.png"}}]}}]}`,
		`{"choices":[{"message":{"images":[{"image_url":{"url":"data:image/png;base64,bm90LWFuLWltYWdl"}}]}}]}`,
		`{"choices":[{"message":{"images":[{"image_url":{"url":"data:image/png;base64,iVBORw0KGgo="}}]}}]}`,
		strings.Replace(generatedImageFixture(true), `,"finish_reason":"stop"}`, `,"finish_reason":"stop"},{"message":{"images":[{"image_url":{"url":"data:image/png;base64,`+testPNGBase64+`"}}]}}`, 1),
	} {
		t.Run(first[:20]+string(rune(len(first))), func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var payload map[string]any
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Error(err)
				}
				if r.URL.Path != "/one/v1/chat/completions" && r.URL.Path != "/two/v1/chat/completions" {
					t.Errorf("wrong endpoint %s", r.URL.Path)
				}
				if payload["stream"] != false || payload["modalities"] == nil {
					t.Error("image intent lost")
				}
				w.Header().Set("Content-Type", "application/json")
				if strings.HasPrefix(r.URL.Path, "/one/") {
					io.WriteString(w, first)
				} else {
					io.WriteString(w, generatedImageFixture(true))
				}
			}))
			defer upstream.Close()
			store := testStore(t)
			key := seedImageGateway(t, store, upstream.URL)
			if _, err := store.DB().Exec(`UPDATE downstream_keys SET save_content=1 WHERE id=?`, key.ID); err != nil {
				t.Fatal(err)
			}
			server := testServer(t, store)
			w := request(server.Handler(), http.MethodPost, "/v1/images/generations", server.cfg.APIHost, key.DisplayPrefix, []byte(`{"model":"general-chat","prompt":"Draw a blue circle","n":1,"response_format":"b64_json"}`))
			if w.Code != 200 || calls.Load() != 2 {
				t.Fatalf("status=%d calls=%d body=%s", w.Code, calls.Load(), w.Body.String())
			}
			var response struct {
				Data []struct {
					Base64 string `json:"b64_json"`
					MIME   string `json:"media_type"`
				} `json:"data"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || len(response.Data) != 1 || response.Data[0].Base64 != testPNGBase64 || response.Data[0].MIME != "image/png" {
				t.Fatalf("incorrect image response %s", w.Body.String())
			}
			var count, success, fallback int
			var attempts, content string
			if err := store.DB().QueryRow(`SELECT count(*),success,fallback_count,attempts_json FROM request_logs`).Scan(&count, &success, &fallback, &attempts); err != nil {
				t.Fatal(err)
			}
			if count != 1 || success != 1 || fallback != 1 || !strings.Contains(attempts, `"error_stage":"decode"`) {
				t.Fatalf("count=%d success=%d fallback=%d attempts=%s", count, success, fallback, attempts)
			}
			if err := store.DB().QueryRow(`SELECT prompt_json||response_text FROM request_contents`).Scan(&content); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(content, testPNGBase64) || strings.Contains(attempts, testPNGBase64) {
				t.Fatal("image bytes leaked to persisted content")
			}
		})
	}
}

func TestImageAPIAuthACLAndDailyLimit(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		io.WriteString(w, generatedImageFixture(true))
	}))
	defer upstream.Close()
	store := testStore(t)
	key := seedImageGateway(t, store, upstream.URL)
	server := testServer(t, store)
	body := []byte(`{"model":"general-chat","prompt":"draw"}`)
	if w := request(server.Handler(), "POST", "/v1/images/generations", server.cfg.APIHost, "", body); w.Code != 401 {
		t.Fatalf("auth=%d", w.Code)
	}
	if w := request(server.Handler(), "POST", "/v1/images/generations", server.cfg.AdminHost, key.DisplayPrefix, body); w.Code != 405 {
		t.Fatalf("host isolation=%d", w.Code)
	}
	if _, err := store.DB().Exec(`UPDATE downstream_keys SET permission_mode='selected' WHERE id=?`, key.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`DELETE FROM downstream_key_models WHERE key_id=?`, key.ID); err != nil {
		t.Fatal(err)
	}
	if w := request(server.Handler(), "POST", "/v1/images/generations", server.cfg.APIHost, key.DisplayPrefix, body); w.Code != 403 {
		t.Fatalf("ACL=%d %s", w.Code, w.Body.String())
	}
	if calls.Load() != 0 {
		t.Fatal("unauthorized image request reached upstream")
	}
	if _, err := store.DB().Exec(`UPDATE downstream_keys SET permission_mode='all',daily_limit=1 WHERE id=?`, key.ID); err != nil {
		t.Fatal(err)
	}
	for _, want := range []int{200, 429} {
		if w := request(server.Handler(), "POST", "/v1/images/generations", server.cfg.APIHost, key.DisplayPrefix, body); w.Code != want {
			t.Fatalf("limit got=%d want=%d %s", w.Code, want, w.Body.String())
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("upstream calls=%d", calls.Load())
	}
}

func TestImagePlaygroundPreviewDoesNotDuplicateBase64InDebug(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, generatedImageFixture(false)) }))
	defer upstream.Close()
	store := testStore(t)
	server := testServer(t, store)
	body, _ := json.Marshal(playgroundInput{TargetType: "temporary", BaseURL: upstream.URL + "/v1", APIKey: "fake", Protocol: ProtocolOpenAI, Request: json.RawMessage(`{"model":"image","modalities":["text","image"],"stream":false,"messages":[{"role":"user","content":"draw"}]}`)})
	r := httptest.NewRequest("POST", "/admin/api/tools/playground", strings.NewReader(string(body)))
	w := httptest.NewRecorder()
	server.adminPlayground(w, r)
	var result struct {
		Success  bool             `json:"success"`
		Images   []GeneratedImage `json:"images"`
		Response json.RawMessage  `json:"response"`
		Usage    Usage            `json:"usage"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || !result.Success || len(result.Images) != 1 {
		t.Fatalf("invalid playground response %s err=%v", w.Body.String(), err)
	}
	if strings.Contains(string(result.Response), testPNGBase64) || strings.Count(w.Body.String(), testPNGBase64) != 1 {
		t.Fatal("binary duplicated in diagnostics")
	}
	if result.Usage.OutputTokens != nil || result.Usage.Quality != "unknown" {
		t.Fatalf("image tokens were invented: %#v", result.Usage)
	}
}

func TestGeneratedImageValidation(t *testing.T) {
	images, err := parseGeneratedImages(t.Context(), []byte(generatedImageFixture(false)))
	if err != nil || len(images) != 1 {
		t.Fatalf("images=%d err=%v", len(images), err)
	}
	decoded, _ := base64.StdEncoding.DecodeString(testPNGBase64)
	if images[0].Bytes != len(decoded) {
		t.Fatal("incorrect decoded size")
	}
	for _, url := range []string{"data:image/svg+xml;base64,PHN2Zz48L3N2Zz4=", "data:image/jpeg;base64," + testPNGBase64, "data:image/png;base64,%%%%", "data:image/png;base64,iVBORw0KGgo=", "http://127.0.0.1/secret"} {
		payload := strings.Replace(generatedImageFixture(false), "data:image/png;base64,"+testPNGBase64, url, 1)
		if _, err := parseGeneratedImages(t.Context(), []byte(payload)); err == nil {
			t.Fatalf("accepted unsafe image %s", url)
		}
	}
}

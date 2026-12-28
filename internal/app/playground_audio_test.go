package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func playgroundCallJSON(t *testing.T, server *Server, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/admin/api/tools/playground", strings.NewReader(body))
	req.Host = server.cfg.AdminHost
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	w := httptest.NewRecorder()
	server.adminPlayground(w, req)
	return w
}

func TestPlaygroundTranscriptionsMultipartOrderDurationCostAndTelemetry(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	route := audioTestRoute(t, store, "pg-transcribe", ProtocolOpenAI, "gpt-transcribe")
	minutePrice := int64(4_500_000) // $0.0045/min; no input/output token prices.
	if _, err := store.UpdateRoute(ctx, route.ID, RouteInput{
		ProviderModelID: route.ProviderModelID, Alias: route.Alias, Enabled: true, PublicVisible: true,
		CostType: "paid", Pricing: &RoutePricing{AudioMinutePriceNano: &minutePrice},
		Capabilities: route.Capabilities,
	}); err != nil {
		t.Fatal(err)
	}
	server := testServer(t, store)

	audioBytes := []byte("RIFF\x00\xffplayground-audio-bytes\x00WAVE")
	var gotParts [][2]string
	var gotFilename, gotFileCT string
	nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPost || r.URL.Path != transcriptionEndpoint {
			t.Fatalf("unexpected upstream request: %s %s", r.Method, r.URL)
		}
		reader, err := r.MultipartReader()
		if err != nil {
			t.Fatal(err)
		}
		for {
			part, err := reader.NextRawPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(part)
			if err != nil {
				t.Fatal(err)
			}
			if part.FormName() == "file" {
				gotFilename = part.FileName()
				gotFileCT = part.Header.Get("Content-Type")
			}
			gotParts = append(gotParts, [2]string{part.FormName(), string(data)})
		}
		return nativeHandlerJSON(r, 200, `{"text":"你好世界","languages":[{"code":"zh"}],"usage":{"type":"duration","seconds":9}}`), nil
	})

	payload, err := json.Marshal(map[string]any{
		"api":         "transcriptions",
		"target_type": "route",
		"target_id":   route.ID,
		"request": map[string]any{
			"z_flag":                    true,
			"model":                     route.Alias,
			"language":                  "zh",
			"temperature":               0.25,
			"timestamp_granularities[]": []string{"word", "segment"},
			"file": map[string]any{
				"data":         base64.StdEncoding.EncodeToString(audioBytes),
				"filename":     "clip.wav",
				"content_type": "audio/wav",
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	w := playgroundCallJSON(t, server, string(payload))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}

	wantParts := [][2]string{
		{"model", "gpt-transcribe"},
		{"language", "zh"},
		{"temperature", "0.25"},
		{"timestamp_granularities[]", "word"},
		{"timestamp_granularities[]", "segment"},
		{"z_flag", "true"},
		{"file", string(audioBytes)},
	}
	if !reflect.DeepEqual(gotParts, wantParts) {
		t.Fatalf("multipart parts mismatch:\ngot=%q\nwant=%q", gotParts, wantParts)
	}
	if gotFilename != "clip.wav" || gotFileCT != "audio/wav" {
		t.Fatalf("wrong file metadata: filename=%q content_type=%q", gotFilename, gotFileCT)
	}

	var result map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result["api"] != "transcriptions" || result["success"] != true || result["http_status"] != float64(200) ||
		result["text"] != "你好世界" || result["actual_route"] != route.Alias || result["credentials_persisted"] != false {
		t.Fatalf("unexpected playground transcription result: %#v", result)
	}
	if result["cost_nano"] != float64(675_000) {
		t.Fatalf("wrong duration cost_nano: %#v", result["cost_nano"])
	}
	breakdown, ok := result["cost_breakdown"].(map[string]any)
	if !ok || breakdown["audio_duration_ms"] != float64(9_000) || breakdown["audio_duration_cost_nano"] != float64(675_000) {
		t.Fatalf("wrong cost_breakdown: %#v", result["cost_breakdown"])
	}
	if respObj, ok := result["response"].(map[string]any); !ok || respObj["text"] != "你好世界" {
		t.Fatalf("missing parsed JSON response: %#v", result["response"])
	}
	if bytes.Contains(w.Body.Bytes(), []byte("playground-audio-bytes")) {
		t.Fatalf("raw audio leaked into playground response: %s", w.Body.String())
	}

	// Verify telemetry endpoint and request log columns.
	item := telemetryLog(t, store, transcriptionEndpoint, result["request_id"].(string))
	if item["source"] != "playground" || item["key_name"] != "Playground" || item["endpoint"] != transcriptionEndpoint ||
		item["audio_duration_seconds"] != float64(9) || item["cost_nano"] != int64(675_000) {
		t.Fatalf("unexpected transcription request log: %#v", item)
	}
}

func TestPlaygroundTranscriptionsTextFormatAndDefaultFileMetadata(t *testing.T) {
	store := testStore(t)
	route := audioTestRoute(t, store, "pg-text-fmt", ProtocolOpenAI, "gpt-transcribe")
	server := testServer(t, store)

	var gotFilename, gotCT string
	nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
		reader, err := r.MultipartReader()
		if err != nil {
			t.Fatal(err)
		}
		for {
			part, err := reader.NextRawPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			if part.FormName() == "file" {
				gotFilename = part.FileName()
				gotCT = part.Header.Get("Content-Type")
			}
			_, _ = io.Copy(io.Discard, part)
		}
		return &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": {"text/plain; charset=utf-8"}},
			Body:       io.NopCloser(strings.NewReader("plain transcript line\n")),
			Request:    r,
		}, nil
	})

	payload := fmt.Sprintf(`{"api":"transcriptions","target_type":"route","target_id":%d,"request":{"model":%q,"response_format":"text","file":{"data":%q}}}`,
		route.ID, route.Alias, base64.StdEncoding.EncodeToString([]byte("abc")))
	w := playgroundCallJSON(t, server, payload)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if gotFilename != "audio" || gotCT != "application/octet-stream" {
		t.Fatalf("wrong default file metadata: filename=%q ct=%q", gotFilename, gotCT)
	}
	var result map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result["text"] != "plain transcript line\n" {
		t.Fatalf("wrong text format result: %#v", result)
	}
	if _, hasResp := result["response"]; hasResp {
		t.Fatalf("non-JSON response should not populate response field: %#v", result)
	}
}

func TestPlaygroundDecisionsPassthroughCostAndTelemetry(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	route := decisionsTestRoute(t, store, "pg-decisions", ProtocolOpenAI, "gpt-6-luna")
	inPrice, outPrice := int64(2_000_000_000), int64(0)
	if _, err := store.UpdateRoute(ctx, route.ID, RouteInput{
		ProviderModelID: route.ProviderModelID, Alias: route.Alias, Enabled: true, PublicVisible: true,
		CostType: "paid", InputPriceNano: &inPrice, OutputPriceNano: &outPrice,
		Pricing:      &RoutePricing{CachedInputPriceNano: int64ptr(500_000_000)},
		Capabilities: route.Capabilities,
	}); err != nil {
		t.Fatal(err)
	}
	server := testServer(t, store)

	upstreamResp := `{"model":"gpt-6-luna","answers":[{"type":"choice","name":"c0","choice":"极化","probabilities":[{"value":"计划","probability":0.03},{"value":"极化","probability":0.97}],"confidence":0.94}],"usage":{"input_tokens":122,"input_tokens_details":{"cached_tokens":22,"cache_write_tokens":0},"output_tokens":0,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":122}}`
	var sentModel string
	nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPost || r.URL.Path != decisionsEndpoint {
			t.Fatalf("unexpected upstream request: %s %s", r.Method, r.URL)
		}
		var doc map[string]any
		if err := json.NewDecoder(r.Body).Decode(&doc); err != nil {
			t.Fatal(err)
		}
		sentModel, _ = doc["model"].(string)
		return nativeHandlerJSON(r, 200, upstreamResp), nil
	})

	body := fmt.Sprintf(`{"api":"decisions","target_type":"route","target_id":%d,"request":{"model":%q,"input":"判断意图","questions":[{"type":"choice","name":"c0","instructions":"选择","choices":["计划","极化"]}]}}`, route.ID, route.Alias)
	w := playgroundCallJSON(t, server, body)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if sentModel != "gpt-6-luna" {
		t.Fatalf("upstream model not rewritten: %q", sentModel)
	}
	var result map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	// 100 uncached * $2/1M + 22 cached * $0.5/1M = 200_000 + 11_000 = 211_000 nano USD.
	if result["api"] != "decisions" || result["success"] != true || result["http_status"] != float64(200) ||
		result["text"] != "" || result["actual_route"] != route.Alias || result["cost_nano"] != float64(211_000) {
		t.Fatalf("unexpected decisions playground result: %#v", result)
	}
	answers, ok := result["answers"].([]any)
	if !ok || len(answers) != 1 || answers[0].(map[string]any)["choice"] != "极化" {
		t.Fatalf("wrong decisions answers: %#v", result["answers"])
	}
	if respObj, ok := result["response"].(map[string]any); !ok || respObj["model"] != "gpt-6-luna" {
		t.Fatalf("wrong decisions response: %#v", result["response"])
	}
	if upReqs, ok := result["upstream_requests"].([]any); !ok || len(upReqs) != 1 {
		t.Fatalf("missing upstream_requests capture: %#v", result["upstream_requests"])
	}
	item := telemetryLog(t, store, decisionsEndpoint, result["request_id"].(string))
	if item["source"] != "playground" || item["key_name"] != "Playground" || item["endpoint"] != decisionsEndpoint || item["cost_nano"] != int64(211_000) {
		t.Fatalf("unexpected decisions telemetry log: %#v", item)
	}
}

func TestPlaygroundTranscriptionsAndDecisionsValidationACLAndTempProtocol(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	route := audioTestRoute(t, store, "pg-val", ProtocolOpenAI, "gpt-transcribe")
	key, err := store.CreateKey(ctx, KeyInput{Name: "restricted", PermissionMode: "selected", AllowedModels: []string{"other-model"}}, "sk-gw-pg-restricted-key-12345678")
	if err != nil {
		t.Fatal(err)
	}
	server := testServer(t, store)
	nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
		t.Fatalf("invalid or denied playground call reached upstream: %s", r.URL)
		return nil, nil
	})

	validB64 := base64.StdEncoding.EncodeToString([]byte("audio"))
	for _, tc := range []struct {
		name   string
		body   string
		status int
		code   string
	}{
		{"transcriptions key ACL rejected", fmt.Sprintf(`{"api":"transcriptions","target_type":"route","target_id":%d,"key_id":%d,"request":{"model":%q,"file":{"data":%q}}}`, route.ID, key.ID, route.Alias, validB64), 403, "model_not_allowed"},
		{"decisions key ACL rejected", fmt.Sprintf(`{"api":"decisions","target_type":"route","target_id":%d,"key_id":%d,"request":{"model":%q,"input":"hi","questions":[{"type":"predicate","instructions":"ok?"}]}}`, route.ID, key.ID, route.Alias), 403, "model_not_allowed"},
		{"transcriptions non-openai temporary rejected", fmt.Sprintf(`{"api":"transcriptions","target_type":"temporary","protocol":"anthropic","base_url":"https://api.example/v1","api_key":"k","request":{"model":"gpt-transcribe","file":{"data":%q}}}`, validB64), 400, "unsupported_protocol"},
		{"decisions non-openai temporary rejected", `{"api":"decisions","target_type":"temporary","protocol":"gemini","base_url":"https://api.example/v1","api_key":"k","request":{"model":"gpt-6-luna","input":"hi","questions":[{"type":"predicate","instructions":"ok?"}]}}`, 400, "unsupported_protocol"},
		{"transcriptions stream true rejected", fmt.Sprintf(`{"api":"transcriptions","target_type":"route","target_id":%d,"request":{"model":%q,"stream":true,"file":{"data":%q}}}`, route.ID, route.Alias, validB64), 400, "unsupported_stream"},
		{"transcriptions object field rejected", fmt.Sprintf(`{"api":"transcriptions","target_type":"route","target_id":%d,"request":{"model":%q,"chunking_strategy":{"type":"server_vad"},"file":{"data":%q}}}`, route.ID, route.Alias, validB64), 400, "invalid_field"},
		{"transcriptions missing file rejected", fmt.Sprintf(`{"api":"transcriptions","target_type":"route","target_id":%d,"request":{"model":%q}}`, route.ID, route.Alias), 400, "missing_file"},
		{"transcriptions invalid base64 rejected", fmt.Sprintf(`{"api":"transcriptions","target_type":"route","target_id":%d,"request":{"model":%q,"file":{"data":"not-base64!!!"}}}`, route.ID, route.Alias), 400, "invalid_file"},
		{"transcriptions data URL prefix rejected", fmt.Sprintf(`{"api":"transcriptions","target_type":"route","target_id":%d,"request":{"model":%q,"file":{"data":"data:audio/wav;base64,%s"}}}`, route.ID, route.Alias, validB64), 400, "invalid_file"},
		{"decisions stream true rejected", fmt.Sprintf(`{"api":"decisions","target_type":"route","target_id":%d,"request":{"model":%q,"input":"hi","questions":[{"type":"predicate","instructions":"ok?"}],"stream":true}}`, route.ID, route.Alias), 400, "unsupported_stream"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := playgroundCallJSON(t, server, tc.body)
			if w.Code != tc.status {
				t.Fatalf("status=%d want=%d body=%s", w.Code, tc.status, w.Body.String())
			}
			var env struct {
				Error struct {
					Type string `json:"type"`
					Code string `json:"code"`
				} `json:"error"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
				t.Fatalf("invalid error JSON: %s", w.Body.String())
			}
			if env.Error.Code != tc.code {
				t.Fatalf("code=%q want=%q body=%s", env.Error.Code, tc.code, w.Body.String())
			}
		})
	}

	// 24 MiB upload limit produces 413 mentioning size limit.
	oversized := httptest.NewRequest(http.MethodPost, "/admin/api/tools/playground", strings.NewReader("{}"))
	oversized.Host = server.cfg.AdminHost
	oversized.ContentLength = (24 << 20) + 1
	w := httptest.NewRecorder()
	server.adminPlayground(w, oversized)
	if w.Code != http.StatusRequestEntityTooLarge || !strings.Contains(strings.ToLower(w.Body.String()), "too large") {
		t.Fatalf("oversized playground response=%d %s", w.Code, w.Body.String())
	}

	// Ensure temporary OpenAI target works over SSE too.
	app, httpSrv, finished := playgroundSSEFixture(t, 10*time.Millisecond)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"gpt-6-luna","answers":[{"type":"predicate","probability":0.8}]}`)
	}))
	t.Cleanup(up.Close)
	sseBody := fmt.Sprintf(`{"api":"decisions","target_type":"temporary","protocol":"openai","base_url":%q,"api_key":"k","request":{"model":"gpt-6-luna","input":"hi","questions":[{"type":"predicate","instructions":"ok?"}]}}`, up.URL)
	resp, _ := playgroundSSERequest(t, app, httpSrv, sseBody, "text/event-stream", true, true, 5*time.Second)
	sseResult := playgroundSSEResult(t, keepAliveFrames(resp))
	awaitKeepAliveHandler(t, finished)
	if sseResult["api"] != "decisions" || sseResult["success"] != true {
		t.Fatalf("unexpected temporary decisions SSE result: %#v", sseResult)
	}
}

package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const audioTestEndpoint = "/v1/audio/transcriptions"

func audioTestRoute(t *testing.T, store *Store, name, protocol, model string) Route {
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

func audioTestRequest(t *testing.T, token string, fields [][2]string, file []byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for _, field := range fields {
		if err := writer.WriteField(field[0], field[1]); err != nil {
			t.Fatal(err)
		}
	}
	if file != nil {
		header := make(textproto.MIMEHeader)
		header.Set("Content-Disposition", `form-data; name="file"; filename="sample.wav"`)
		header.Set("Content-Type", "audio/wav")
		part, err := writer.CreatePart(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = part.Write(file); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, audioTestEndpoint, &body)
	req.Host = "api.example.invalid"
	req.RemoteAddr = "127.0.0.1:32123"
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	return req
}

func audioTestSend(server *Server, req *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	server.Handler().ServeHTTP(w, req)
	return w
}

func audioTestRequireError(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	nativeHandlerRequireStatus(t, response, status)
	var envelope struct {
		Error struct {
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

func TestAudioTranscriptionsPreservesMultipartAndOpaqueResponse(t *testing.T) {
	for _, fixture := range []struct {
		name, contentType, response string
		status                      int
	}{
		{"json", "application/json", `{"text":"hello","future":{"opaque":[true,null,9007199254740993]}}`, 200},
		{"text", "text/plain; charset=utf-8", "hello\nwith exact trailing newline\n", 201},
		{"srt", "application/x-subrip", "1\n00:00:00,000 --> 00:00:01,000\nhello\n", 200},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			store := testStore(t)
			route := audioTestRoute(t, store, "multipart", ProtocolOpenAI, "gpt-4o-transcribe")
			token := nativeHandlerKey(t, store, "audio-multipart", KeyInput{})
			server := testServer(t, store)
			file := []byte("RIFF\x00\xffprivate-audio-marker\x00WAVE\r\n")
			fields := [][2]string{{"model", route.Alias}, {"language", "zh"}, {"prompt", "Names: Ada, 李"}, {"response_format", fixture.name}, {"temperature", "0.25"}, {"timestamp_granularities[]", "word"}, {"timestamp_granularities[]", "segment"}, {"future_option", `{"keep":[true,null]}`}}
			want := map[string][]string{}
			for _, field := range fields {
				want[field[0]] = append(want[field[0]], field[1])
			}
			want["model"] = []string{route.UpstreamModel}
			calls := 0
			nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != http.MethodPost || r.URL.Path != audioTestEndpoint {
					t.Fatalf("upstream request=%s %s", r.Method, r.URL)
				}
				if r.Header.Get("Authorization") != "Bearer synthetic-multipart-credential" {
					t.Fatal("provider credential was not selected")
				}
				if err := r.ParseMultipartForm(1 << 20); err != nil {
					t.Fatal(err)
				}
				defer r.MultipartForm.RemoveAll()
				if !reflect.DeepEqual(r.MultipartForm.Value, want) {
					t.Fatalf("multipart fields changed: got=%#v want=%#v", r.MultipartForm.Value, want)
				}
				files := r.MultipartForm.File["file"]
				if len(files) != 1 || files[0].Filename != "sample.wav" || files[0].Header.Get("Content-Type") != "audio/wav" {
					t.Fatalf("file metadata changed: %#v", files)
				}
				gotFile, err := files[0].Open()
				if err != nil {
					t.Fatal(err)
				}
				got, err := io.ReadAll(gotFile)
				_ = gotFile.Close()
				if err != nil || !bytes.Equal(got, file) {
					t.Fatalf("file bytes changed: got=%x want=%x err=%v", got, file, err)
				}
				return &http.Response{StatusCode: fixture.status, Header: http.Header{"Content-Type": {fixture.contentType}}, Body: io.NopCloser(strings.NewReader(fixture.response)), Request: r}, nil
			})
			w := audioTestSend(server, audioTestRequest(t, token, fields, file))
			nativeHandlerRequireStatus(t, w, fixture.status)
			if calls != 1 || w.Header().Get("Content-Type") != fixture.contentType || w.Body.String() != fixture.response {
				t.Fatalf("opaque response changed: calls=%d content-type=%q body=%q", calls, w.Header().Get("Content-Type"), w.Body.String())
			}
		})
	}
}

func TestAudioTranscriptionsOrderedPartsOverHTTP(t *testing.T) {
	store := testStore(t)
	fields := [][2]string{
		{"include[]", "logprobs"}, {"model", "general-chat"}, {"stream", "false"},
		{"chunking_strategy", "auto"}, {"include[]", "future"}, {"language", "en"},
	}
	want := append([][2]string(nil), fields...)
	want[1][1] = "upstream-model"
	want = append(want, [2]string{"file", "RIFF\x00\xff\r\nWAVE"})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reader, err := r.MultipartReader()
		if err != nil {
			t.Error(err)
			return
		}
		var got [][2]string
		for {
			part, err := reader.NextRawPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Error(err)
				return
			}
			data, err := io.ReadAll(part)
			if err != nil {
				t.Error(err)
				return
			}
			got = append(got, [2]string{part.FormName(), string(data)})
		}
		if r.URL.Path != "/one/v1/audio/transcriptions" || !reflect.DeepEqual(got, want) {
			t.Errorf("unexpected upstream path or parts: %s %q", r.URL.Path, got)
		}
		w.Header().Set("Content-Type", "text/vtt")
		io.WriteString(w, "WEBVTT\n\n")
	}))
	defer up.Close()
	key, _ := seedGateway(t, store, up.URL+"/one/v1", up.URL+"/two/v1")
	req := audioTestRequest(t, key.DisplayPrefix, fields, []byte(want[len(want)-1][1]))
	w := audioTestSend(testServer(t, store), req)
	nativeHandlerRequireStatus(t, w, 200)
	if w.Header().Get("Content-Type") != "text/vtt" || w.Body.String() != "WEBVTT\n\n" {
		t.Fatalf("unexpected VTT response: %s", w.Body.String())
	}
	item := telemetryLog(t, store, audioTestEndpoint, w.Header().Get("X-Request-ID"))
	if item["input_tokens"] != nil || item["output_tokens"] != nil || item["delivery_mode"] != "nonstream" {
		t.Fatalf("unexpected VTT accounting: %#v", item)
	}
}

func TestAudioTranscriptionsValidationAndACL(t *testing.T) {
	store := testStore(t)
	route := audioTestRoute(t, store, "validation", ProtocolOpenAI, "gpt-4o-transcribe")
	token := nativeHandlerKey(t, store, "audio-validation", KeyInput{})
	denied := nativeHandlerKey(t, store, "audio-denied", KeyInput{PermissionMode: "selected", AllowedModels: []string{"some-other-model"}})
	server := testServer(t, store)
	nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
		t.Fatalf("invalid or denied request reached upstream: %s", r.URL)
		return nil, nil
	})
	for _, fixture := range []struct {
		name, token string
		fields      [][2]string
		file        []byte
		status      int
		code        string
	}{
		{"missing model", token, nil, []byte("audio"), 400, "missing_model"},
		{"missing file", token, [][2]string{{"model", route.Alias}}, nil, 400, "missing_file"},
		{"stream unsupported", token, [][2]string{{"model", route.Alias}, {"stream", "true"}}, []byte("audio"), 400, "unsupported_stream"},
		{"model ACL", denied, [][2]string{{"model", route.Alias}}, []byte("audio"), 403, "model_not_allowed"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			w := audioTestSend(server, audioTestRequest(t, fixture.token, fixture.fields, fixture.file))
			audioTestRequireError(t, w, fixture.status, fixture.code)
		})
	}
	oversized := audioTestRequest(t, token, nil, nil)
	oversized.ContentLength = (32 << 20) + 1
	audioTestRequireError(t, audioTestSend(server, oversized), 413, "body_too_large")
	w := request(server.Handler(), http.MethodPost, audioTestEndpoint, "api.example.invalid", token, []byte(`{"model":"`+route.Alias+`","file":"audio"}`))
	audioTestRequireError(t, w, http.StatusUnsupportedMediaType, "unsupported_media_type")
}

func TestAudioTranscriptionsSkipsUnsupportedProtocols(t *testing.T) {
	for _, withOpenAI := range []bool{false, true} {
		name := "only unsupported"
		if withOpenAI {
			name = "mixed group"
		}
		t.Run(name, func(t *testing.T) {
			store := testStore(t)
			unsupported := audioTestRoute(t, store, "unsupported", ProtocolAnthropic, "claude-sonnet-4-5")
			routeIDs := []int64{unsupported.ID}
			if withOpenAI {
				supported := audioTestRoute(t, store, "supported", ProtocolOpenAI, "gpt-4o-transcribe")
				routeIDs = append(routeIDs, supported.ID)
			}
			if _, err := store.CreateGroup(context.Background(), "audio-mixed", routeIDs, true); err != nil {
				t.Fatal(err)
			}
			token := nativeHandlerKey(t, store, "audio-protocol", KeyInput{})
			server := testServer(t, store)
			calls := 0
			nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.Host != "supported.example" {
					t.Fatalf("unsupported provider reached: %s", r.URL)
				}
				return nativeHandlerJSON(r, 200, `{"text":"supported"}`), nil
			})
			w := audioTestSend(server, audioTestRequest(t, token, [][2]string{{"model", "audio-mixed"}}, []byte("audio")))
			if withOpenAI {
				nativeHandlerRequireStatus(t, w, 200)
				if calls != 1 {
					t.Fatalf("supported calls=%d want=1", calls)
				}
			} else {
				audioTestRequireError(t, w, 400, "unsupported_endpoint")
				if calls != 0 {
					t.Fatalf("unsupported request forwarded: calls=%d", calls)
				}
			}
		})
	}
}

func TestAudioTranscriptionsFailoverReplaysFileAndRewritesEachModel(t *testing.T) {
	store := testStore(t)
	first := audioTestRoute(t, store, "audio-first", ProtocolOpenAI, "gpt-4o-transcribe")
	second := audioTestRoute(t, store, "audio-second", ProtocolOpenAI, "gpt-4o-mini-transcribe")
	if _, err := store.CreateGroup(context.Background(), "audio-fallback", []int64{first.ID, second.ID}, true); err != nil {
		t.Fatal(err)
	}
	token := nativeHandlerKey(t, store, "audio-fallback", KeyInput{})
	server := testServer(t, store)
	file := []byte("RIFF\x00replay-this-exact-audio\xff")
	var hosts []string
	nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
		hosts = append(hosts, r.URL.Host)
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Fatal(err)
		}
		defer r.MultipartForm.RemoveAll()
		wantModel := first.UpstreamModel
		if r.URL.Host == "audio-second.example" {
			wantModel = second.UpstreamModel
		}
		if r.FormValue("model") != wantModel || r.FormValue("language") != "en" {
			t.Fatalf("fallback fields changed: %#v", r.MultipartForm.Value)
		}
		part, _, err := r.FormFile("file")
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(part)
		_ = part.Close()
		if err != nil || !bytes.Equal(got, file) {
			t.Fatalf("fallback file changed: got=%x err=%v", got, err)
		}
		if len(hosts) == 1 {
			return nativeHandlerJSON(r, 500, `{"error":{"message":"temporary provider failure"}}`), nil
		}
		return nativeHandlerJSON(r, 200, `{"text":"fallback success"}`), nil
	})
	w := audioTestSend(server, audioTestRequest(t, token, [][2]string{{"model", "audio-fallback"}, {"language", "en"}}, file))
	nativeHandlerRequireStatus(t, w, 200)
	if !reflect.DeepEqual(hosts, []string{"audio-first.example", "audio-second.example"}) || w.Body.String() != `{"text":"fallback success"}` {
		t.Fatalf("fallback hosts=%v response=%s", hosts, w.Body.String())
	}
	item := telemetryLog(t, store, audioTestEndpoint, w.Header().Get("X-Request-ID"))
	if item["fallback_count"] != 1 {
		t.Fatalf("fallback was not accounted: %#v", item)
	}
}

func TestAudioTranscriptionsCancellationStopsWithoutFallback(t *testing.T) {
	store := testStore(t)
	first := audioTestRoute(t, store, "cancel-first", ProtocolOpenAI, "gpt-4o-transcribe")
	second := audioTestRoute(t, store, "cancel-second", ProtocolOpenAI, "gpt-4o-mini-transcribe")
	if _, err := store.CreateGroup(context.Background(), "audio-cancel", []int64{first.ID, second.ID}, true); err != nil {
		t.Fatal(err)
	}
	token := nativeHandlerKey(t, store, "audio-cancel", KeyInput{})
	server := testServer(t, store)
	started := make(chan struct{})
	var calls atomic.Int32
	nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := audioTestRequest(t, token, [][2]string{{"model", "audio-cancel"}}, []byte("audio")).WithContext(ctx)
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		server.Handler().ServeHTTP(w, req)
		close(done)
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("upstream request did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("client cancellation did not stop transcription")
	}
	if calls.Load() != 1 {
		t.Fatalf("canceled request attempted fallback: calls=%d", calls.Load())
	}
	item := telemetryLog(t, store, audioTestEndpoint, w.Header().Get("X-Request-ID"))
	if item["success"] != false || item["http_status"] != 0 || item["final_error"] != "downstream_closed" {
		t.Fatalf("cancellation was not logged: %#v", item)
	}
}

func TestAudioTranscriptionsUsageAndSafeRequestLog(t *testing.T) {
	for _, fixture := range []struct {
		name, usage string
		tokens      bool
	}{
		{"tokens", `{"type":"tokens","input_tokens":13,"output_tokens":7,"total_tokens":20,"input_token_details":{"audio_tokens":11,"text_tokens":2}}`, true},
		{"duration", `{"type":"duration","seconds":12.5}`, false},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			store := testStore(t)
			route := audioTestRoute(t, store, "audio-usage", ProtocolOpenAI, "gpt-4o-transcribe")
			inputPrice, outputPrice := int64(2_000_000), int64(3_000_000)
			if _, err := store.UpdateRoute(context.Background(), route.ID, RouteInput{ProviderModelID: route.ProviderModelID, Alias: route.Alias, Enabled: true, PublicVisible: true, CostType: "paid", InputPriceNano: &inputPrice, OutputPriceNano: &outputPrice}); err != nil {
				t.Fatal(err)
			}
			token := nativeHandlerKey(t, store, "audio-usage", KeyInput{SaveContent: true})
			server := testServer(t, store)
			response := `{"text":"transcription","usage":` + fixture.usage + `}`
			nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
				return nativeHandlerJSON(r, 200, response), nil
			})
			w := audioTestSend(server, audioTestRequest(t, token, [][2]string{{"model", route.Alias}}, []byte("private-audio-file-marker")))
			nativeHandlerRequireStatus(t, w, 200)
			if w.Body.String() != response {
				t.Fatalf("usage response changed: %s", w.Body.String())
			}
			item := telemetryLog(t, store, audioTestEndpoint, w.Header().Get("X-Request-ID"))
			if item["success"] != true || item["model"] != route.Alias {
				t.Fatalf("request metadata lost: %#v", item)
			}
			var prompt map[string]string
			promptJSON, ok := item["prompt"].(string)
			if !ok || json.Unmarshal([]byte(promptJSON), &prompt) != nil || !reflect.DeepEqual(prompt, map[string]string{"file": "[audio 25 bytes]"}) {
				t.Fatalf("saved audio prompt must contain only the file placeholder: %#v", item)
			}
			if fixture.tokens {
				if item["input_tokens"] != int64(13) || item["output_tokens"] != int64(7) || item["usage_quality"] != "real" || item["cost_nano"] != int64(47) {
					t.Fatalf("token accounting incorrect: %#v", item)
				}
			} else {
				for _, key := range []string{"input_tokens", "output_tokens", "cost_nano"} {
					if item[key] != nil {
						t.Fatalf("duration usage invented %s: %#v", key, item)
					}
				}
			}
			raw, ok := item["usage_raw"].(json.RawMessage)
			if !ok {
				t.Fatalf("raw transcription usage missing: %#v", item)
			}
			var gotUsage, wantUsage any
			if err := json.Unmarshal(raw, &gotUsage); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(fixture.usage), &wantUsage); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(gotUsage, wantUsage) {
				t.Fatalf("usage detail changed: got=%#v want=%#v", gotUsage, wantUsage)
			}
			encoded, err := json.Marshal(item)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(encoded, []byte("private-audio-file-marker")) || bytes.Contains(encoded, []byte("synthetic-audio-usage-credential")) {
				t.Fatalf("audio or provider credential persisted in request log")
			}
		})
	}
}

func TestAudioTranscriptionsModelCatalogAdvertisesSupportedEndpoint(t *testing.T) {
	store := testStore(t)
	supported := audioTestRoute(t, store, "audio-catalog", ProtocolOpenAI, "gpt-4o-transcribe")
	unsupported := audioTestRoute(t, store, "audio-catalog-anthropic", ProtocolAnthropic, "claude-sonnet-4-5")
	token := nativeHandlerKey(t, store, "audio-catalog", KeyInput{})
	server := testServer(t, store)
	nativeHandlerTransport(server, func(r *http.Request) (*http.Response, error) {
		t.Fatalf("model catalog reached upstream: %s", r.URL)
		return nil, nil
	})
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
			advertised = advertised || endpoint == audioTestEndpoint
		}
		if model.ID == supported.Alias {
			found = true
			if !reflect.DeepEqual(model.Endpoints, []string{audioTestEndpoint}) {
				t.Fatalf("transcription endpoint missing: %#v", model)
			}
		}
		if model.ID == unsupported.Alias && advertised {
			t.Fatalf("unsupported protocol advertised transcription: %#v", model)
		}
	}
	if !found {
		t.Fatalf("transcription alias missing: %s", w.Body.String())
	}
}

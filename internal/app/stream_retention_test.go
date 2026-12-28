package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"
)

// Read the client-visible answer independently of the gateway's text collector.
func checkRetainedChatWire(t *testing.T, wire, want string, interrupted bool) {
	t.Helper()
	var answer strings.Builder
	for frame := range strings.SplitSeq(wire, "\n\n") {
		data, ok := strings.CutPrefix(frame, "data: ")
		if !ok || data == "[DONE]" {
			continue
		}
		var event struct {
			Choices []struct{ Delta struct{ Content string } }
		}
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			t.Fatal(err)
		}
		for _, choice := range event.Choices {
			answer.WriteString(choice.Delta.Content)
		}
	}
	if answer.String() != want || strings.Count(wire, "data: [DONE]\n\n") != boolInt(!interrupted) ||
		strings.Count(wire, `"stream_interrupted"`) != boolInt(interrupted) {
		t.Fatalf("wrong client answer or terminal: received %d bytes, want %d, interrupted=%t", answer.Len(), len(want), interrupted)
	}
}

func TestPublicChatStreamRetention(t *testing.T) {
	const limit = 1 << 20
	prefix := strings.Repeat("x", limit-3)
	// A four-byte rune crosses the limit. The ellipsis then fills exactly
	// three bytes, so the stored length alone cannot reveal truncation.
	over := []string{prefix, "😀", "a", "中", "tail"}
	for _, tc := range []struct {
		name        string
		parts       []string
		save        bool
		stored      string
		usage       string
		interrupted bool
	}{
		{"off", over, false, "", "", false},
		{"exact", []string{prefix, "中"}, true, prefix + "中", openAIContractUsage, false},
		{"crossing", over, true, prefix + "…", `{"choices":[],"usage":{"prompt_tokens":999}}`, false},
		{"interrupted-real", []string{"a", "😀"}, true, "a😀", openAIContractUsage, true},
		{"interrupted-estimated", []string{"汉", "字", "😀"}, true, "汉字😀", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			app, key, _ := loopbackApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				for _, part := range tc.parts {
					idleFixtureFrame(w, fmt.Sprintf(`{"choices":[{"index":0,"delta":{"content":%q}}]}`, part))
				}
				if !tc.interrupted {
					idleFixtureFrame(w, idleFinishChunk)
				}
				if tc.usage != "" {
					idleFixtureFrame(w, tc.usage)
				}
				if !tc.interrupted {
					idleFixtureFrame(w, "[DONE]")
				}
			}))
			s := app.store
			if _, err := s.UpdateKey(t.Context(), key.ID, KeyInput{Name: key.Name, SaveContent: tc.save}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.DB().ExecContext(t.Context(), `UPDATE routes SET cost_type='paid',input_price_nano=1000000,output_price_nano=5000000`); err != nil {
				t.Fatal(err)
			}
			w := request(app.Handler(), http.MethodPost, loopbackEndpoint, app.cfg.APIHost, key.DisplayPrefix, []byte(keepAliveChatBody))
			full := strings.Join(tc.parts, "")
			checkRetainedChatWire(t, w.Body.String(), full, tc.interrupted)
			id := w.Header().Get("X-Request-ID")
			log := telemetryLog(t, s, loopbackEndpoint, id)
			if w.Code != 200 || calls.Load() != 1 || log["success"] != !tc.interrupted || log["fallback_count"] != 0 || log["route"] != "route-1" {
				t.Fatalf("status=%d calls=%d success=%v route=%v", w.Code, calls.Load(), log["success"], log["route"])
			}

			// The estimate includes the role and newline in "user:hello\n".
			// One missing upstream count requires estimating both totals.
			in, out, quality := int64(3), int64((utf8.RuneCountInString(full)+3)/4), "estimated"
			var cost any
			if tc.usage == openAIContractUsage {
				in, out, quality, cost = 17, 3, "real", int64(32)
			}
			if log["input_tokens"] != in || log["output_tokens"] != out || log["usage_quality"] != quality || log["cost_nano"] != cost {
				t.Fatalf("input=%v output=%v quality=%v cost=%v", log["input_tokens"], log["output_tokens"], log["usage_quality"], log["cost_nano"])
			}
			var rows, truncated int
			err := s.DB().QueryRowContext(t.Context(), `SELECT count(*),COALESCE(max(truncated),0) FROM request_contents WHERE request_id=?`, id).Scan(&rows, &truncated)
			stored, _ := log["response"].(string)
			if err != nil || rows != boolInt(tc.save) || truncated != boolInt(tc.save && len(full) > limit) || stored != tc.stored {
				t.Fatalf("stored rows=%d bytes=%d truncated=%d err=%v", rows, len(stored), truncated, err)
			}
			delete(log, "response")
			outcome := "complete"
			if tc.interrupted {
				outcome = "upstream_interrupted"
			}
			assertStreamTelemetry(t, log, "native_stream", outcome, 200, true, true)
		})
	}
}

func TestPublicChatStreamRetentionFailedFlush(t *testing.T) {
	const failed = `{"choices":[{"index":0,"delta":{"content":"unsent"}}],"usage":{"prompt_tokens":17,"completion_tokens":3}}`
	app, key, _ := loopbackApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, diagnosticSSE(idleTextChunk, failed, idleFinishChunk, "[DONE]"))
	}))
	if _, err := app.store.UpdateKey(t.Context(), key.ID, KeyInput{Name: key.Name, SaveContent: true}); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, loopbackEndpoint, strings.NewReader(keepAliveChatBody))
	r.Host = app.cfg.APIHost
	r.Header.Set("Authorization", "Bearer "+key.DisplayPrefix)
	w := &telemetryFlushFailure{ResponseRecorder: httptest.NewRecorder()}
	app.Handler().ServeHTTP(w, r)
	log := telemetryLog(t, app.store, loopbackEndpoint, w.Header().Get("X-Request-ID"))
	assertStreamTelemetry(t, log, "native_stream", "client_canceled", 200, true, true)
	if log["response"] != "x" || log["success"] != false || log["input_tokens"] != int64(17) || log["output_tokens"] != int64(3) || log["usage_quality"] != "real" {
		t.Fatal("failed flush must not append unsent text or discard the usage already read")
	}
}

func TestPublicChatStreamRetentionPrompt(t *testing.T) {
	app, key, _ := loopbackApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, diagnosticSSE(idleTextChunk, idleFinishChunk, "[DONE]"))
	}))
	if _, err := app.store.UpdateKey(t.Context(), key.ID, KeyInput{Name: key.Name, SaveContent: true}); err != nil {
		t.Fatal(err)
	}
	// Position the four-byte character in the redacted JSON, not the raw upload.
	short, err := ValidateChatRequest([]byte(keepAliveChatBody))
	if err != nil {
		t.Fatal(err)
	}
	before, _, ok := strings.Cut(string(redactedPromptJSON(short)), "hello")
	if !ok {
		t.Fatal("missing prompt in fixture")
	}
	padding := strings.Repeat("x", (1<<20)-3-len(before))
	body := strings.Replace(keepAliveChatBody, "hello", padding+"😀more", 1)
	w := request(app.Handler(), http.MethodPost, loopbackEndpoint, app.cfg.APIHost, key.DisplayPrefix, []byte(body))
	var prompt, response string
	var truncated int
	err = app.store.DB().QueryRowContext(t.Context(), `SELECT prompt_json,response_text,truncated FROM request_contents WHERE request_id=?`,
		w.Header().Get("X-Request-ID")).Scan(&prompt, &response, &truncated)
	if err != nil || w.Code != 200 || truncated != 1 || prompt != before+padding+"…" || response != "x" {
		t.Fatalf("unexpected saved prompt: status=%d bytes=%d truncated=%d err=%v", w.Code, len(prompt), truncated, err)
	}
}

func TestPublicChatStreamRetentionSynthesized(t *testing.T) {
	const tool = `"arguments":{"n":9007199254740993}`
	answer := strings.Repeat("x", 1<<20) + "尾"
	var calls atomic.Int32
	app, key, _ := loopbackApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body struct{ Stream bool }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if body.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":%q,"tool_calls":[{"id":"t","type":"function","function":{"name":"read",%s}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":11,"completion_tokens":7}}`, answer, tool)
	}))
	if _, err := app.store.UpdateKey(t.Context(), key.ID, KeyInput{Name: key.Name, SaveContent: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := app.store.DB().ExecContext(t.Context(), `UPDATE routes SET cap_input_image_override='supported',cap_output_text_override='supported'`); err != nil {
		t.Fatal(err)
	}
	body := `{"model":"route-1","stream":true,"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,` + testPNGBase64 + `"}}]}]}`
	w := request(app.Handler(), http.MethodPost, loopbackEndpoint, app.cfg.APIHost, key.DisplayPrefix, []byte(body))
	wire := w.Body.String()
	checkRetainedChatWire(t, wire, answer, false)
	id := w.Header().Get("X-Request-ID")
	log := telemetryLog(t, app.store, loopbackEndpoint, id)
	var truncated int
	err := app.store.DB().QueryRowContext(t.Context(), `SELECT truncated FROM request_contents WHERE request_id=?`, id).Scan(&truncated)
	if err != nil || truncated != 1 || log["response"] != answer[:1<<20]+"…" || calls.Load() != 2 || !strings.Contains(wire, tool) || log["success"] != true ||
		log["output_tokens"] != int64(7) || log["input_tokens"] != int64(11) || log["cost_nano"] != int64(0) || log["tps_quality"] != "unknown" {
		t.Fatalf("synthesized answer, tool or accounting changed: status=%d calls=%d truncated=%d err=%v", w.Code, calls.Load(), truncated, err)
	}
	delete(log, "response")
	assertStreamTelemetry(t, log, "nonstream_synthesized", "complete", 200, true, true)
}

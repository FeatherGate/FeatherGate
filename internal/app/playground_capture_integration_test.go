package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

const captureResponsesRequest = `{"api":"responses","target_type":"temporary","base_url":"http://127.0.0.1:1/v1","api_key":"synthetic","protocol":"openai","request":{"model":"example","input":"hi","stream":true}}`

const captureCompleted = `data: {"type":"response.completed","response":{"id":"resp_capture","status":"completed","output":[{"content":[{"type":"output_text","text":"末尾"},{"type":"refusal","text":"skip"},{"type":"output_text","text":"正文"}]}],"usage":{"input_tokens":8,"output_tokens":11}}}` + "\n\n"

func captureTransport(app *Server, stream string) {
	nativeHandlerTransport(app, func(r *http.Request) (*http.Response, error) {
		resp := nativeHandlerJSON(r, http.StatusOK, stream)
		resp.Header.Set("Content-Type", "text/event-stream")
		return resp, nil
	})
}

func TestPlaygroundCaptureLongStreams(t *testing.T) {
	app := testServer(t, testStore(t))
	t.Cleanup(app.CloseUpstreams)
	// The preview ends inside a UTF-8 sequence. Every visible character,
	// including those after the preview, still belongs to the next turn.
	const limit = 2 << 20
	comment := ": " + strings.Repeat("a", limit-3) + "界\r\n\r\n"
	delta := "data: {\"type\":\"response.output_text.delta\",\"delta\":\"迟到\"}\r\n\r\n"
	chatPart := strings.Repeat("x", 720<<10)
	chatFrame := fmt.Sprintf("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"%s\"}}]}\n\n", chatPart)
	chatTail := `data: {"choices":[{"index":0,"delta":{"content":"结束"},"finish_reason":"stop"}],"usage":{"prompt_tokens":8,"completion_tokens":11}}` + "\n\ndata: [DONE]\n\n"
	for _, tc := range []struct {
		name, request, stream, text string
	}{
		{"chat", playgroundSSEBody(t, "http://127.0.0.1:1/v1", true), strings.Repeat(chatFrame, 3) + chatTail, strings.Repeat(chatPart, 3) + "结束"},
		{"native-delta", captureResponsesRequest, comment + delta + delta + captureCompleted, "迟到迟到"},
		{"native-completed", captureResponsesRequest, comment + captureCompleted, "末尾正文"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			captureTransport(app, tc.stream)
			w := playgroundCallJSON(t, app, tc.request)
			var got struct {
				Success bool
				Text    string
				Raw     string `json:"raw_sse"`
				Status  int    `json:"http_status"`
				ID      string `json:"request_id"`
				Usage   Usage
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || !got.Success || w.Code != 200 || got.Status != 200 {
				t.Fatalf("failed result status=%d inner=%d err=%v", w.Code, got.Status, err)
			}
			if got.Text != tc.text || got.Usage.Quality != "real" || got.Usage.OutputTokens == nil || *got.Usage.OutputTokens != 11 {
				t.Fatalf("late text or usage lost: bytes=%d, usage=%+v", len(got.Text), got.Usage)
			}
			if tc.name == "chat" {
				// Chat's adapter rewrites the model and SSE fields.
				if len(got.Raw) != limit+len("…") || !strings.HasSuffix(got.Raw, "…") {
					t.Fatalf("unexpected chat preview size %d", len(got.Raw))
				}
			} else if got.Raw != truncateUTF8(tc.stream, limit) {
				t.Fatalf("native preview changed: bytes=%d", len(got.Raw))
			}
			var tokens, contents int
			if err := app.store.db.QueryRow("SELECT output_tokens,(SELECT COUNT(*) FROM request_contents WHERE request_id=?) FROM request_logs WHERE id=?", got.ID, got.ID).Scan(&tokens, &contents); err != nil || tokens != 11 || contents != 0 {
				t.Fatalf("logs: tokens=%d contents=%d err=%v", tokens, contents, err)
			}
		})
	}
}

func TestPlaygroundCaptureNativeFailureSSE(t *testing.T) {
	app, server, finished := playgroundSSEFixture(t, 10*time.Millisecond)
	stream := `data: {"type":"response.output_text.delta","delta":"partial"}` + "\n\n" +
		`data: {"type":"response.failed","response":{"id":"resp_fail","status":"failed","usage":{"input_tokens":8,"output_tokens":11}}}` + "\n\n"
	captureTransport(app, stream)
	response, _ := playgroundSSERequest(t, app, server, captureResponsesRequest, "text/event-stream", true, true, 5*time.Second)
	result := playgroundSSEResult(t, keepAliveFrames(response))
	awaitKeepAliveHandler(t, finished)
	usage, _ := result["usage"].(map[string]any)
	if result["success"] != false || result["http_status"] != float64(200) || result["raw_sse"] != stream || result["text"] != "partial" || usage["output_tokens"] != float64(11) {
		t.Fatalf("unexpected failure result: %#v", result)
	}
	playgroundSSEAssertAudit(t, app.store, result)
}

func TestPlaygroundCaptureCommittedTimeout(t *testing.T) {
	app := testServer(t, testStore(t))
	t.Cleanup(app.CloseUpstreams)
	const first = `data: {"type":"response.output_text.delta","delta":"first"}` + "\n\n"
	nativeHandlerTransport(app, func(r *http.Request) (*http.Response, error) {
		body := io.MultiReader(strings.NewReader(first), iotest.ErrReader(errUpstreamIdleTimeout))
		return &http.Response{StatusCode: http.StatusAccepted, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(body), Request: r}, nil
	})
	w := playgroundCallJSON(t, app, captureResponsesRequest)
	var got struct {
		Success bool
		Text    string
		Raw     string `json:"raw_sse"`
		Status  int    `json:"http_status"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Success || got.Status != http.StatusAccepted || got.Text != "first" ||
		!strings.HasPrefix(got.Raw, first) || strings.Count(got.Raw, "stream_interrupted") != 1 || !strings.Contains(got.Raw, `"timeout_stage":"idle"`) {
		t.Fatalf("committed timeout result: %+v err=%v", got, err)
	}
}

// Exercise the whole handler with an opaque transcript much larger than the
// preview and a small visible answer. Measure the same workload before/after.
func BenchmarkPlaygroundResponsesCapture(b *testing.B) {
	store, err := OpenStore(b.TempDir() + "/capture.db")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { store.Close() })
	app := testServer(b, store)
	b.Cleanup(app.CloseUpstreams)
	stream := strings.Repeat(": "+strings.Repeat("x", 256<<10)+"\n\n", 32) + captureCompleted
	captureTransport(app, stream)
	b.SetBytes(int64(len(stream)))
	b.ReportAllocs()
	for b.Loop() {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/admin/api/tools/playground", strings.NewReader(captureResponsesRequest))
		app.adminPlayground(w, r)
		if w.Code != http.StatusOK || w.Body.Len() < 2<<20 {
			b.Fatalf("unexpected performance fixture: status=%d bytes=%d", w.Code, w.Body.Len())
		}
	}
}

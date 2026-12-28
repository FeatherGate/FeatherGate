package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPlaygroundNativeCaptureTransfer(t *testing.T) {
	const body = `{"id":"resp_transfer","object":"response","status":"completed","output":[]}`
	g, route := nativeResponsesTestGateway(t, func(r *http.Request) (*http.Response, error) {
		return nativeResponsesTestResponse(body, false), nil
	})
	var capture playgroundNativeCapture
	var first *byte
	result := g.executeNativeResponses(withPlaygroundRun(t.Context()), &capture, route, http.MethodPost, "responses", "", nil, false, nil,
		func(_ context.Context, raw json.RawMessage) error {
			first = &raw[0] // transport's validated buffer before the write
			return nil
		})
	if result.Err != nil || !result.Committed || result.HTTPStatus != 200 || result.Attempt.Status != "success" ||
		string(capture.body) != body || &capture.body[0] != first {
		t.Fatalf("native transfer failed or copied the body: %v", result.Err)
	}
}

func TestPlaygroundNativeResponsePressure(t *testing.T) {
	app, _, _ := loopbackApp(t, http.NotFoundHandler())
	m := useMemoryLimit(t, app, 64)
	const chunks = 5
	delta := strings.Repeat("x", 512<<10)
	frame := `data: {"type":"response.output_text.delta","delta":"` + delta + `"}` + "\n\n"
	var observed int64
	nativeHandlerTransport(app, func(r *http.Request) (*http.Response, error) {
		tail := strings.NewReader(captureCompleted)
		src := io.MultiReader(strings.NewReader(strings.Repeat(frame, chunks)), playgroundReadFunc(func(p []byte) (int, error) {
			observed = m.Snapshot().ResponseBytes
			// A billable response must still finish under new pressure.
			m.SetLimit(1)
			return tail.Read(p)
		}))
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(src), Request: r}, nil
	})
	w := playgroundCallJSON(t, app, captureResponsesRequest)
	var got struct {
		Success bool
		Text    string
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 || !got.Success || got.Text != strings.Repeat(delta, chunks) {
		t.Fatalf("late pressure interrupted response: status=%d bytes=%d err=%v", w.Code, len(got.Text), err)
	}
	if observed < int64(len(got.Text)+playgroundPreviewBytes) || m.Snapshot().PeakResponseBytes < int64(len(got.Text)+w.Body.Len()) {
		t.Fatalf("missing retained deltas or final JSON: during=%d peak=%d", observed, m.Snapshot().PeakResponseBytes)
	}
	checkPlaygroundIdle(t, app, 1)
}

type playgroundResultWriter struct {
	*httptest.ResponseRecorder
	sizes  []int
	failAt int
}

func (w *playgroundResultWriter) Write(p []byte) (int, error) {
	w.sizes = append(w.sizes, len(p))
	if len(w.sizes) == w.failAt {
		return 0, io.ErrClosedPipe
	}
	return w.ResponseRecorder.Write(p)
}

func TestPlaygroundTerminalFrameWrites(t *testing.T) {
	app := &Server{sseKeepAliveInterval: time.Hour}
	text := strings.Repeat("x", 64<<10)
	payload := `{"text":"` + text + `"}`
	for _, fail := range []int{0, 2, 3, 4} {
		w := &playgroundResultWriter{ResponseRecorder: httptest.NewRecorder(), failAt: fail}
		r := httptest.NewRequest(http.MethodPost, playgroundAdmissionPath, nil)
		r.Header.Set("Accept", "text/event-stream")
		response := app.startPlaygroundResponse(w, r)
		response.writeResult(map[string]any{"text": text})
		err := response.ctx.Err()
		response.Close()
		if fail != 0 {
			if err == nil || len(w.sizes) != fail {
				t.Fatalf("continued after write failure at %d: sizes=%v err=%v", fail, w.sizes, err)
			}
			continue
		}
		if err != nil || len(w.sizes) != 4 || w.sizes[2] != len(payload) ||
			w.Body.String() != ": keep-alive\n\nevent: result\ndata: "+payload+"\n\n" {
			t.Fatalf("invalid terminal result: sizes=%v err=%v", w.sizes, err)
		}
	}
}

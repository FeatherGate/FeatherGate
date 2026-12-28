package app

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	replayModel = "--x\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\nroute-1\r\n"
	replayFile  = "--x\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.wav\"\r\n\r\n"
	replayEnd   = "\r\n--x--\r\n"
)

func TestTranscriptionReplayExpansion(t *testing.T) {
	// Each empty part is valid and still needs a boundary and a blank line.
	// The upstream writer uses a longer boundary than the one-byte input.
	body := replayModel + strings.Repeat("--x\r\n\r\n\r\n", 18000) + replayFile + "RIFF" + replayEnd
	app, token := sharedAdmissionServer(t, 256)
	nativeHandlerTransport(app, func(r *http.Request) (*http.Response, error) {
		t.Error("oversized replay reached upstream")
		return nativeHandlerJSON(r, 400, `{}`), nil
	})
	r := httptest.NewRequest(http.MethodPost, transcriptionEndpoint, strings.NewReader(body))
	r.Host = app.cfg.APIHost
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "multipart/form-data; boundary=x")
	audioTestRequireError(t, audioTestSend(app, r), 413, "request_too_complex")
	checkSharedAdmission(t, app, 0, 0, 0, 0)
}

func TestTranscriptionReplayUsesActualModelLength(t *testing.T) {
	const model = "short-id"
	body := replayModel + strings.Repeat("--x\r\n\r\n\r\n", 17767) + replayFile + "RIFF" + replayEnd
	var calls atomic.Int32
	app, key, _ := loopbackApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		// 17,770 boundaries grow by 59 bytes and the real model adds one.
		got, err := io.ReadAll(r.Body)
		if err != nil || len(got)-len(body) != 1_048_431 || int64(len(got)) != r.ContentLength ||
			!bytes.Contains(got, []byte("\r\n\r\n"+model+"\r\n")) || !bytes.Contains(got, []byte("RIFF")) {
			t.Errorf("incorrect near-limit replay: growth=%d err=%v", len(got)-len(body), err)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"text":"ok"}`)
	}))
	send := func(upstream string) *httptest.ResponseRecorder {
		t.Helper()
		if _, err := app.store.DB().Exec("UPDATE provider_models SET upstream_model=? WHERE id=(SELECT provider_model_id FROM routes WHERE route_alias='route-1')", upstream); err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, transcriptionEndpoint, strings.NewReader(body))
		r.Host = app.cfg.APIHost
		r.Header.Set("Authorization", "Bearer "+key.DisplayPrefix)
		r.Header.Set("Content-Type", "multipart/form-data; boundary=x")
		return audioTestSend(app, r)
	}
	// The same input cannot accommodate a full-length manual model ID.
	audioTestRequireError(t, send(strings.Repeat("m", 300)), 413, "request_too_complex")
	checkSharedAdmission(t, app, 0, 0, 0, 0)
	if w := send(model); w.Code != 200 || calls.Load() != 1 || w.Body.String() != `{"text":"ok"}` {
		t.Fatalf("eligible short model: HTTP %d calls=%d", w.Code, calls.Load())
	}
	checkSharedAdmission(t, app, 0, 0, 1, 1)
}

func TestTranscriptionReplayLongModel(t *testing.T) {
	app, token := sharedAdmissionServer(t, 256)
	var id, modelID int64
	if err := app.store.DB().QueryRow("SELECT id,provider_model_id FROM routes WHERE route_alias='route-1'").Scan(&id, &modelID); err != nil {
		t.Fatal(err)
	}
	// Simulate a discovered identifier beyond the maximum safe rewrite.
	if _, err := app.store.DB().Exec("UPDATE provider_models SET upstream_model=? WHERE id=?", strings.Repeat("x", transcriptionReplaySlack+512), modelID); err != nil {
		t.Fatal(err)
	}
	calls := 0
	nativeHandlerTransport(app, func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Path != "/two/v1/audio/transcriptions" {
			t.Error("dispatched an oversized route")
		}
		return nativeHandlerJSON(r, 200, `{"text":"ok"}`), nil
	})
	send := func(model string) *httptest.ResponseRecorder {
		return audioTestSend(app, audioTestRequest(t, token, [][2]string{{"model", model}}, []byte("RIFF")))
	}
	audioTestRequireError(t, send("route-1"), 413, "request_too_complex")
	body := fmt.Sprintf(`{"api":"transcriptions","target_type":"route","target_id":%d,"request":{"model":"m","file":{"data":"YQ=="}}}`, id)
	audioTestRequireError(t, playgroundCallJSON(t, app, body), 413, "request_too_complex")
	checkSharedAdmission(t, app, 0, 0, 0, 0)
	if w := send("general-chat"); w.Code != 200 || calls != 1 {
		t.Fatalf("expected only the eligible second route, status=%d calls=%d", w.Code, calls)
	}
	checkSharedAdmission(t, app, 0, 0, 1, 1)
}

func TestTranscriptionReplayExactSize(t *testing.T) {
	const repeated = "X-Meta: first\r\nX-Meta: second\r\n"
	const transfer = "Content-Transfer-Encoding: quoted-printable\r\n"
	body := replayModel +
		"--x\r\nContent-Disposition: form-data; name=\"stream\"\r\n\r\n  false  \r\n" +
		"--x\r\n\r\n\r\n" + "--x\r\n" + repeated + transfer + "\r\n=FF\r\n" +
		replayFile + "RIFF\x00\xffWAVE" + replayEnd
	in, err := parseTranscription([]byte(body), "x")
	if err != nil {
		t.Fatal(err)
	}
	form := in.transcription
	// Five parts plus the final boundary grow from one byte to sixty.
	base := len(body) + 6*(60-1) - len("route-1")
	room := len(body) + transcriptionReplaySlack - base
	for _, model := range []string{"x", strings.Repeat("界", 100), strings.Repeat("y", room)} {
		want := base + len(model)
		if size, err := form.replaySize(model); err != nil || size != want {
			t.Fatalf("replay size %d, want %d: %v", size, want, err)
		}
		req, err := form.request(t.Context(), "https://synthetic.invalid", Route{UpstreamModel: model})
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(req.Body)
		req.Body.Close()
		if err != nil || req.ContentLength != int64(want) || len(got) != want ||
			!bytes.Contains(got, []byte(repeated)) || !bytes.Contains(got, []byte(transfer)) || !bytes.Contains(got, []byte("=FF")) {
			t.Fatalf("replay length or fields changed: size=%d want=%d err=%v", len(got), want, err)
		}
	}
	_, err = form.request(t.Context(), "https://synthetic.invalid", Route{UpstreamModel: strings.Repeat("y", room+1)})
	admissionAPIError(t, err, 413, "request_too_complex")
	// Simulate a change to the framing overhead. The writer must not grow.
	form.replayBase--
	_, err = form.request(t.Context(), "https://synthetic.invalid", Route{UpstreamModel: "upstream"})
	admissionAPIError(t, err, 413, "request_too_complex")
}

func TestTranscriptionReplayFullUpload(t *testing.T) {
	raw := make([]byte, 32<<20)
	copy(raw, replayModel+replayFile)
	copy(raw[len(raw)-len(replayEnd):], replayEnd)
	in, err := parseTranscription(raw, "x")
	if err != nil {
		t.Fatal(err)
	}
	route := Route{UpstreamModel: strings.Repeat("m", 300)}
	req, err := in.transcription.request(t.Context(), "https://synthetic.invalid", route)
	if err != nil {
		t.Fatal(err)
	}
	defer req.Body.Close()
	want := int64(len(raw) + 3*(60-1) + len(route.UpstreamModel) - len("route-1"))
	if n, err := io.Copy(io.Discard, req.Body); err != nil || n != want || req.ContentLength != want {
		t.Fatalf("full upload replayed %d bytes, want %d: %v", n, want, err)
	}
}

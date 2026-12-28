package app

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type mixedAPIWorkload struct {
	audio, responses, chat, small int
	responseBytes                 int
}

type mixedAPICall struct {
	group, path, media string
	head, tail         []byte
	reply, want        string
}

const mixedResponses = "/v1/responses"
const mixedAudio = "/v1/audio/transcriptions"

// Each response echoes its client's unique marker. Index the expected
// upstream bodies by digest to check every byte without copying large files.
func (c mixedAPIWorkload) requests() ([]mixedAPICall, map[string]mixedAPICall) {
	const chatHead = `{"messages":[{"content":"`
	const chatTail = `","role":"user"}],"model":"general-chat","stream":false}`
	const audioHead = "--mix\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\ngeneral-chat\r\n--mix\r\nContent-Disposition: form-data; name=\"file\"; filename=\"sample.wav\"\r\nContent-Type: audio/wav\r\n\r\n"
	const audioTail = "\r\n--mix--\r\n"
	const responseTail = `","model":"general-chat"}`
	// Share the large prefixes. Only the trailing marker varies per client.
	text := func(head, tail string, n int) []byte {
		const line = "An offline sample of a longer conversation. "
		needed := n - len(head) - len("end00") - len(tail)
		return []byte(head + strings.Repeat(line, needed/len(line)+1)[:needed])
	}
	chat := text(chatHead, chatTail, 200<<10)
	responses := text(`{"input":"`, responseTail, c.responseBytes)
	audio := make([]byte, len(audioHead)+(5<<20)-len("end00"))
	copy(audio, audioHead)
	copy(audio[len(audioHead):], "RIFF\x00\xffWAVE")
	var calls []mixedAPICall
	expected := map[string]mixedAPICall{}
	large := c.audio + c.responses + c.chat
	for i := range large + c.small {
		tag := fmt.Sprintf("end%02d", i)
		q := mixedAPICall{media: "application/json"}
		h := sha256.New()
		switch {
		case i < c.audio:
			q.group, q.path, q.media = "audio", mixedAudio, "multipart/form-data; boundary=mix"
			q.head, q.tail = audio, []byte(tag+audioTail)
			h.Write(audio[len(audioHead):])
			io.WriteString(h, tag)
			q.reply = `{"text":"` + tag + `","usage":{"type":"tokens","input_tokens":12,"output_tokens":1}}`
		case i < c.audio+c.responses:
			q.group, q.path = "responses", mixedResponses
			q.head, q.tail = responses, []byte(tag+responseTail)
			q.reply = `{"object":"response","id":"resp_` + tag + `","status":"completed","usage":{"input_tokens":12,"output_tokens":1}}`
		default:
			q.group, q.path = "chat", loopbackEndpoint
			q.head, q.tail = chat, []byte(tag+chatTail)
			if i >= large {
				q.group, q.head = "small", []byte(chatHead)
			}
			q.reply = `{"choices":[{"index":0,"message":{"role":"assistant","content":"` + tag + `"},"finish_reason":"stop"}],"model":"upstream-model","usage":{"prompt_tokens":12,"completion_tokens":1}}`
		}
		if q.path != mixedAudio {
			h.Write(q.head)
			h.Write(bytes.Replace(q.tail, []byte("general-chat"), []byte("upstream-model"), 1))
		}
		q.want = strings.Replace(q.reply, "upstream-model", "general-chat", 1)
		expected[string(h.Sum(nil))] = q
		calls = append(calls, q)
	}
	return calls, expected
}

func mixedAPIDigest(r *http.Request) (string, error) {
	h := sha256.New()
	if r.URL.Path == "/one"+mixedAudio {
		// The gateway chooses a new MIME boundary. Verify the rewritten field
		// and hash the complete file, including its final marker, independently.
		parts, err := r.MultipartReader()
		if err != nil {
			return "", err
		}
		model, err := parts.NextRawPart()
		if err != nil || model.FormName() != "model" {
			return "", fmt.Errorf("missing multipart model")
		}
		name, err := io.ReadAll(io.LimitReader(model, 128))
		if err != nil || string(name) != "upstream-model" {
			return "", fmt.Errorf("wrong transcription model")
		}
		file, err := parts.NextRawPart()
		if err != nil || file.FormName() != "file" || file.FileName() != "sample.wav" || file.Header.Get("Content-Type") != "audio/wav" {
			return "", fmt.Errorf("wrong audio part")
		}
		if _, err := io.Copy(h, file); err != nil {
			return "", err
		}
		if _, err := parts.NextRawPart(); err != io.EOF {
			return "", fmt.Errorf("unexpected multipart ending")
		}
	} else if _, err := io.Copy(h, r.Body); err != nil {
		return "", err
	}
	return string(h.Sum(nil)), nil
}

func (q mixedAPICall) send(server *httptest.Server, key string, partial func()) (int, error) {
	body := io.MultiReader(bytes.NewReader(q.head), bytes.NewReader(q.tail))
	req, err := http.NewRequest(http.MethodPost, server.URL+q.path, body)
	if err != nil {
		return 0, err
	}
	req.Host = "api.example.invalid"
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", q.media)
	req.ContentLength = int64(len(q.head) + len(q.tail))
	if q.group != "small" {
		upload := &memoryUpload{Reader: body, remaining: 8 << 10, entered: partial}
		req.Body = io.NopCloser(upload)
		req.Close = true
		req.Header.Set("Expect", "100-continue")
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{Got100Continue: func() { upload.continued.Store(true) }}))
	}
	resp, err := server.Client().Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, err
	}
	if resp.StatusCode == 200 && strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") && string(raw) == q.want {
		return 200, nil
	}
	var api struct{ Error struct{ Code string } }
	if json.Unmarshal(raw, &api) == nil {
		if resp.StatusCode == 503 && api.Error.Code == "request_capacity_unavailable" && resp.Header.Get("Retry-After") == "1" {
			return 503, nil
		}
		if resp.StatusCode == 413 && api.Error.Code == "request_too_complex" && resp.Header.Get("Retry-After") == "" {
			return 413, nil
		}
	}
	return 0, fmt.Errorf("unexpected HTTP %d code=%q", resp.StatusCode, api.Error.Code)
}

// Run each case with -benchtime=1x in a fresh Linux process. One op is a
// wave. Large bodies pause for 150 ms after sending 8 KiB. Small requests
// start once the first large body is in flight.
func BenchmarkMemoryMixedAPIs(b *testing.B) {
	b.Run("Burst", mixedAPIWorkload{audio: 2, responses: 3, chat: 3, small: 16, responseBytes: 200 << 10}.run)
	b.Run("Long", mixedAPIWorkload{audio: 4, responses: 5, chat: 1, responseBytes: 2 << 20}.run)
}

func (c mixedAPIWorkload) run(b *testing.B) {
	calls, expected := c.requests()
	var release atomic.Pointer[time.Time]
	var count, active, peak, uploaded atomic.Int64
	app, key, _ := loopbackApp(b, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		now := active.Add(1)
		defer active.Add(-1)
		for p := peak.Load(); p < now && !peak.CompareAndSwap(p, now); p = peak.Load() {
		}
		digest, err := mixedAPIDigest(r)
		q, ok := expected[digest]
		if err != nil || !ok || r.Method != "POST" || r.URL.Path != "/one"+q.path {
			b.Errorf("wrong upstream request: path=%s known=%t err=%v", r.URL.Path, ok, err)
			w.WriteHeader(400)
			return
		}
		if !idleFixtureWait(r.Context(), time.Until(*release.Load())) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, q.reply)
	}))
	db := app.store.DB()
	if _, err := db.ExecContext(b.Context(), `UPDATE routes SET cost_type='paid',input_price_nano=1000000,output_price_nano=5000000`); err != nil {
		b.Fatal(err)
	}
	server := loopbackServer(b, app.Handler())
	server.Client().Transport.(*http.Transport).ExpectContinueTimeout = 10 * time.Second
	groups := map[string]*memoryResults{"chat": {}, "responses": {}, "audio": {}, "small": {}}
	var all memoryResults
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	b.ReportAllocs()
	b.ResetTimer()
	cpu, haveCPU := benchmarkCPUMicros()
	for range b.N {
		var ready, done sync.WaitGroup
		ready.Add(len(calls))
		start, small := make(chan struct{}), make(chan struct{})
		open := sync.OnceFunc(func() { close(small) })
		partial := func() { uploaded.Add(1); open() }
		var finished atomic.Int32
		results := make([]memoryResult, len(calls))
		for i, q := range calls {
			done.Go(func() {
				ready.Done()
				<-start
				if q.group == "small" {
					<-small
				}
				t := time.Now()
				status, err := q.send(server, key.DisplayPrefix, partial)
				results[i] = memoryResult{status, time.Since(t)}
				// Avoid waiting forever if all large requests fail before 100 Continue.
				if q.group != "small" && int(finished.Add(1)) == len(calls)-c.small {
					open()
				}
				if err != nil {
					b.Errorf("%s client %d: %v", q.group, i, err)
				}
			})
		}
		ready.Wait()
		// A fixed deadline releases upstream work even if some uploads fail.
		until := time.Now().Add(500 * time.Millisecond)
		release.Store(&until)
		close(start)
		done.Wait()
		if b.Failed() {
			b.FailNow()
		}
		for i, r := range results {
			all.add(r.status, r.elapsed)
			groups[calls[i].group].add(r.status, r.elapsed)
		}
	}
	end, validCPU := benchmarkCPUMicros()
	b.StopTimer()
	runtime.ReadMemStats(&after)
	if haveCPU && validCPU {
		b.ReportMetric(float64(end-cpu)/float64(b.N), "cpu-us/op")
	}
	b.ReportMetric(float64(after.NumGC-before.NumGC), "gc-cycles")
	b.ReportMetric(float64(after.PauseTotalNs-before.PauseTotalNs)/1e3, "gc-pause-us")
	var rss syscall.Rusage
	if runtime.GOOS == "linux" && syscall.Getrusage(syscall.RUSAGE_SELF, &rss) == nil {
		b.ReportMetric(float64(rss.Maxrss)/1024, "process-peak-MiB")
	}
	b.ReportMetric(float64(uploaded.Load()), "slow-uploads")
	b.ReportMetric(float64(peak.Load()), "upstream-peak")
	all.report(b, "")
	for group, s := range groups {
		if group != "small" || c.small != 0 {
			s.report(b, group+"-")
		}
	}
	var logs, valid, chat, native, audio, contents int
	err := db.QueryRowContext(b.Context(), `SELECT count(*),count(*) FILTER(WHERE success=1 AND http_status=200
  AND actual_route_alias='route-1' AND fallback_count=0 AND json_array_length(attempts_json)=1
  AND usage_quality='real' AND input_tokens=12 AND output_tokens=1 AND cost_nano=17),
  count(*) FILTER(WHERE t.endpoint=?),count(*) FILTER(WHERE t.endpoint=?),count(*) FILTER(WHERE t.endpoint=?),
  (SELECT count(*) FROM request_contents)
  FROM request_logs l LEFT JOIN request_telemetry t ON t.request_id=l.id`, loopbackEndpoint, mixedResponses, mixedAudio).Scan(&logs, &valid, &chat, &native, &audio, &contents)
	ok := len(all.times)
	if err != nil || logs != ok || valid != ok || contents != 0 || count.Load() != int64(ok) || chat != len(groups["chat"].times)+len(groups["small"].times) || native != len(groups["responses"].times) || audio != len(groups["audio"].times) {
		b.Fatalf("ok=%d calls=%d logs=%d valid=%d chat=%d responses=%d audio=%d contents=%d err=%v", ok, count.Load(), logs, valid, chat, native, audio, contents, err)
	}
}

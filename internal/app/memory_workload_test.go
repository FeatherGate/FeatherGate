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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type memoryWorkload struct {
	name             string
	large, small     int
	size, pairs      int
	slow, chunked    bool
	hold, streamHold time.Duration
}

// One op is a synchronized wave. Run each case with -benchtime=1x in a fresh
// process. MaxRSS includes setup, the client, gateway, SQLite and mock upstream.
// The p95 includes only successes, timed from each client's own start to EOF.
func BenchmarkMemoryWorkload(b *testing.B) {
	for _, c := range []memoryWorkload{
		{name: "Slow128KiB", large: 8, size: 128 << 10, slow: true},
		{name: "Long1MiB", large: 8, size: 1 << 20, pairs: 10000},
		{name: "Mixed", large: 4, small: 24, size: 1 << 20, pairs: 10000, slow: true},
		{name: "Chunked", large: 8, size: 128 << 10, slow: true, chunked: true},
		{name: "Pressure", small: 64, hold: 500 * time.Millisecond},
		{name: "PressureLong", large: 8, size: 1 << 20, pairs: 4096, streamHold: 500 * time.Millisecond},
	} {
		b.Run(c.name, c.run)
	}
}

type memoryRequest struct {
	prefix, tail []byte
	want         string
}

// Share the large prefix across clients. Hash the canonical OpenAI wire body
// including the rewritten model and a distinct final marker for each client.
// This checks every byte without buffering another conversation upstream.
func (c memoryWorkload) requests(b *testing.B) ([]memoryRequest, map[string]string) {
	const pair = `{"content":"a short question","role":"user"},{"content":"a short answer","role":"assistant"},`
	const suffix = `","role":"user"}],"model":"general-chat","stream":true,"stream_options":{"include_usage":true}}`
	prefix := func(size int) []byte {
		var p bytes.Buffer
		p.Grow(size)
		p.WriteString(`{"messages":[`)
		if size > 0 {
			p.WriteString(strings.Repeat(pair, c.pairs))
		}
		p.WriteString(`{"content":"`)
		if size > 0 {
			p.Write(bytes.Repeat([]byte("x"), size-p.Len()-len("end-00")-len(suffix)))
		}
		return p.Bytes()
	}
	// The public response adds the model alias to all three events.
	withModel := func(event string) string {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal([]byte(event), &obj); err != nil {
			b.Fatal(err)
		}
		obj["model"] = json.RawMessage(`"general-chat"`)
		wire, err := json.Marshal(obj)
		if err != nil {
			b.Fatal(err)
		}
		return string(wire)
	}
	large, small := prefix(c.size), prefix(0)
	finish, usage := withModel(idleFinishChunk), withModel(openAIContractUsage)
	requests := make([]memoryRequest, c.large+c.small)
	frames := make(map[string]string, len(requests))
	for i := range requests {
		p := large
		if i >= c.large {
			p = small
		}
		marker := fmt.Sprintf("end-%02d", i)
		h := sha256.New()
		h.Write(p)
		io.WriteString(h, marker+strings.Replace(suffix, "general-chat", "upstream-model", 1))
		frame := strings.Replace(idleTextChunk, `"x"`, `"`+marker+`"`, 1)
		frames[string(h.Sum(nil))] = frame
		want := diagnosticSSE(withModel(frame), finish, usage, "[DONE]")
		requests[i] = memoryRequest{p, []byte(marker + suffix), want}
	}
	return requests, frames
}

func (c memoryWorkload) run(b *testing.B) {
	requests, frames := c.requests(b)
	var calls, active, peak atomic.Int64
	app, key, _ := loopbackApp(b, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		now := active.Add(1)
		defer active.Add(-1)
		for p := peak.Load(); p < now && !peak.CompareAndSwap(p, now); p = peak.Load() {
		}
		h := sha256.New()
		n, err := io.Copy(h, r.Body)
		frame, valid := frames[string(h.Sum(nil))]
		if err != nil || !valid || r.URL.Path != "/one/v1/chat/completions" {
			b.Errorf("unexpected upstream request: path=%s bytes=%d valid=%t err=%v", r.URL.Path, n, valid, err)
			w.WriteHeader(400)
			return
		}
		if c.hold > 0 && !idleFixtureWait(r.Context(), c.hold) {
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if c.streamHold > 0 {
			idleFixtureFrame(w, frame)
			if !idleFixtureWait(r.Context(), c.streamHold) {
				return
			}
			io.WriteString(w, diagnosticSSE(idleFinishChunk, openAIContractUsage, "[DONE]"))
		} else {
			io.WriteString(w, diagnosticSSE(frame, idleFinishChunk, openAIContractUsage, "[DONE]"))
		}
	}))
	db := app.store.DB()
	if _, err := db.ExecContext(b.Context(), `UPDATE routes SET cost_type='paid',input_price_nano=1000000,output_price_nano=5000000`); err != nil {
		b.Fatal(err)
	}
	server := loopbackServer(b, app.Handler())
	server.Client().Transport.(*http.Transport).ExpectContinueTimeout = 10 * time.Second

	var all, large, small memoryResults
	var uploads atomic.Int64
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	b.ReportAllocs()
	b.ResetTimer()
	start, okStart := benchmarkCPUMicros()
	for range b.N {
		for i, r := range c.wave(b, server, key.DisplayPrefix, requests, &uploads) {
			all.add(r.status, r.elapsed)
			if i < c.large {
				large.add(r.status, r.elapsed)
			} else {
				small.add(r.status, r.elapsed)
			}
		}
	}
	end, okEnd := benchmarkCPUMicros()
	b.StopTimer()
	runtime.ReadMemStats(&after)
	if okStart && okEnd {
		b.ReportMetric(float64(end-start)/float64(b.N), "cpu-us/op")
	}
	b.ReportMetric(float64(after.NumGC-before.NumGC), "gc-cycles")
	b.ReportMetric(float64(after.PauseTotalNs-before.PauseTotalNs)/1e3, "gc-pause-us")
	var rss syscall.Rusage
	if runtime.GOOS == "linux" && syscall.Getrusage(syscall.RUSAGE_SELF, &rss) == nil {
		b.ReportMetric(float64(rss.Maxrss)/1024, "process-peak-MiB")
	}
	b.ReportMetric(float64(peak.Load()), "upstream-peak")
	if c.slow {
		b.ReportMetric(float64(uploads.Load()), "slow-uploads")
	}
	all.report(b, "")
	if c.large > 0 && c.small > 0 {
		large.report(b, "large-")
		small.report(b, "small-")
	}

	var logs, valid, telemetry, contents int
	err := db.QueryRowContext(b.Context(), `SELECT count(*),count(*) FILTER (WHERE success=1 AND http_status=200
		AND actual_route_alias='route-1' AND fallback_count=0 AND json_array_length(attempts_json)=1
		AND usage_quality='real' AND input_tokens=17 AND output_tokens=3 AND cost_nano=32),
		(SELECT count(*) FROM request_telemetry), (SELECT count(*) FROM request_contents) FROM request_logs`).
		Scan(&logs, &valid, &telemetry, &contents)
	ok := len(all.times)
	if err != nil || logs != ok || valid != ok || telemetry != ok || contents != 0 || calls.Load() != int64(ok) {
		b.Fatalf("ok=%d logs=%d valid=%d telemetry=%d contents=%d upstream=%d err=%v", ok, logs, valid, telemetry, contents, calls.Load(), err)
	}
}

type memoryResult struct {
	status  int
	elapsed time.Duration
}

func (c memoryWorkload) wave(b *testing.B, server *httptest.Server, key string, requests []memoryRequest, uploads *atomic.Int64) []memoryResult {
	results := make([]memoryResult, len(requests))
	var ready, workers sync.WaitGroup
	ready.Add(len(requests))
	begin, entered := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(entered) })
	partial := func() {
		uploads.Add(1)
		release()
	}
	for i, req := range requests {
		workers.Go(func() {
			ready.Done()
			<-begin
			// In Mixed, let the first large request start its upload before
			// releasing the other clients. A pre-body refusal must unblock them too.
			if c.large > 0 && c.small > 0 && i > 0 {
				<-entered
			}
			t := time.Now()
			status, err := req.send(server, key, c.slow && i < c.large, c.chunked, partial)
			release()
			if err != nil {
				b.Errorf("client %d: %v", i, err)
			}
			results[i] = memoryResult{status, time.Since(t)}
		})
	}
	ready.Wait()
	close(begin)
	workers.Wait()
	if b.Failed() {
		b.FailNow()
	}
	return results
}

type memoryResults struct {
	times              []time.Duration
	capacity, tooLarge int
}

func (s *memoryResults) add(status int, elapsed time.Duration) {
	switch status {
	case 200:
		s.times = append(s.times, elapsed)
	case 503:
		s.capacity++
	case 413:
		s.tooLarge++
	}
}

func (s memoryResults) report(b *testing.B, prefix string) {
	b.ReportMetric(float64(len(s.times)), prefix+"ok")
	b.ReportMetric(float64(s.capacity), prefix+"capacity503")
	b.ReportMetric(float64(s.tooLarge), prefix+"tooLarge413")
	if n := len(s.times); n > 0 {
		slices.Sort(s.times)
		b.ReportMetric(float64(s.times[(n*95+99)/100-1])/1e3, prefix+"total-p95-us")
	}
}

// Pause only after the HTTP transport has written the first 8 KiB. A timer
// starting at dial time would conflate server admission waits with uploads.
type memoryUpload struct {
	io.Reader
	continued atomic.Bool
	entered   func()
	remaining int
}

func (u *memoryUpload) Read(p []byte) (int, error) {
	if !u.continued.Load() {
		return 0, fmt.Errorf("body requested without 100 Continue")
	}
	if u.remaining > 0 {
		n, err := u.Reader.Read(p[:min(len(p), u.remaining)])
		u.remaining -= n
		return n, err
	} else if u.entered != nil {
		u.entered()
		u.entered = nil
		time.Sleep(150 * time.Millisecond)
	}
	return u.Reader.Read(p)
}

func (q memoryRequest) send(server *httptest.Server, key string, slow, chunked bool, entered func()) (int, error) {
	body := io.MultiReader(bytes.NewReader(q.prefix), bytes.NewReader(q.tail))
	req, err := http.NewRequest(http.MethodPost, server.URL+loopbackEndpoint, body)
	if err != nil {
		return 0, err
	}
	if !chunked {
		req.ContentLength = int64(len(q.prefix) + len(q.tail))
	}
	if slow {
		upload := &memoryUpload{Reader: body, entered: entered, remaining: 8 << 10}
		req.Body = io.NopCloser(upload)
		req.Close = true
		req.Header.Set("Expect", "100-continue")
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
			Got100Continue: func() { upload.continued.Store(true) },
		}))
	}
	req.Host = "api.example.invalid"
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := server.Client().Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, err
	}
	if resp.StatusCode == 200 && strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") && string(raw) == q.want {
		return 200, nil
	}
	var problem struct{ Error struct{ Code string } }
	if json.Unmarshal(raw, &problem) == nil {
		switch {
		case resp.StatusCode == 503 && problem.Error.Code == "request_capacity_unavailable" && resp.Header.Get("Retry-After") == "1":
			return 503, nil
		case resp.StatusCode == 413 && (problem.Error.Code == "request_too_complex" || problem.Error.Code == "body_too_large"):
			return 413, nil
		}
	}
	return 0, fmt.Errorf("unexpected HTTP %d: %.512s", resp.StatusCode, raw)
}

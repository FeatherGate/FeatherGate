package app

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/FeatherGate/FeatherGate/internal/admission"
)

type chatWorkload struct {
	name           string
	clients, input int
	delay, spacing time.Duration
	longStream     bool
	mixedText      bool
}

func chatPayload(n int) (string, string) {
	if n == 0 {
		return keepAliveChatBody, "hello"
	}
	prompt := strings.Repeat("a", n)
	return strings.Replace(keepAliveChatBody, "hello", prompt, 1), prompt
}

// One op is one offered request. Use -benchtime=100x for a single full wave.
// Unlike BenchmarkGatewayLoopback, a rejected client does not immediately retry.
func BenchmarkChatTraffic(b *testing.B) {
	const delay = 500 * time.Millisecond
	for _, c := range []chatWorkload{
		{name: "Fast", clients: 1},
		{name: "Burst100", clients: 100},
		{name: "Burst100Delay500ms", clients: 100, delay: delay},
		{name: "Paced100Delay500ms", clients: 100, delay: delay, spacing: 25 * time.Millisecond},
		{name: "Input128KiB", clients: 1, input: 128 << 10},
		{name: "Input1MiB", clients: 1, input: 1 << 20},
		{name: "Output1MiB", clients: 1, longStream: true},
	} {
		b.Run(c.name, c.run)
	}
}

// A lower concurrency level makes the per-request cost comparable when
// both builds can admit all four clients. Include digits and Unicode to
// exercise the lossless JSON path separately from plain text.
func BenchmarkParallelPayload(b *testing.B) {
	for _, c := range []chatWorkload{
		{name: "Short", clients: 4},
		{name: "LongInput", clients: 4, input: 1 << 20},
		{name: "LongOutput", clients: 4, longStream: true},
		{name: "MixedOutput", clients: 4, longStream: true, mixedText: true},
		{name: "EightInputs", clients: 8, input: 1 << 20},
	} {
		b.Run(c.name, c.run)
	}
}

// The client, gateway and upstream share this process. Exclude the CPU
// cost of benchmark setup, the timer's allocation snapshots and log checks.
func benchmarkCPUMicros() (int64, bool) {
	var usage syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &usage) != nil {
		return 0, false
	}
	return (usage.Utime.Nano() + usage.Stime.Nano()) / 1000, true
}

func (c chatWorkload) run(b *testing.B) {
	body, prompt := chatPayload(c.input)
	input := []byte(`"content":"` + prompt + `"`)
	chunk, frames := "x", 1
	if c.longStream {
		chunk, frames = strings.Repeat("x", 4096), 256
		if c.mixedText {
			chunk = strings.Repeat("中文 2026 API!", 256)
		}
	}
	frame := strings.Replace(idleTextChunk, `"x"`, `"`+chunk+`"`, 1)
	marker := []byte(`"content":"` + chunk + `"`)
	var calls, active, peak atomic.Int64
	app, key, _ := loopbackApp(b, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		now := active.Add(1)
		defer active.Add(-1)
		for p := peak.Load(); p < now && !peak.CompareAndSwap(p, now); p = peak.Load() {
		}
		var raw bytes.Buffer
		raw.Grow(len(body) + 1024)
		if _, err := raw.ReadFrom(r.Body); err != nil || !bytes.Contains(raw.Bytes(), input) || !bytes.Contains(raw.Bytes(), []byte(`"model":"upstream-model"`)) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if c.delay != 0 && !idleFixtureWait(r.Context(), c.delay) {
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for range frames {
			idleFixtureFrame(w, frame)
		}
		idleFixtureFrame(w, `{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":1}}`)
		idleFixtureFrame(w, "[DONE]")
	}))
	db := app.store.DB()
	if _, err := db.ExecContext(b.Context(), `UPDATE routes SET cost_type='paid',input_price_nano=1000000,output_price_nano=5000000`); err != nil {
		b.Fatal(err)
	}
	server := loopbackServer(b, app.Handler())

	type timing struct{ first, total time.Duration }
	wave := make([]timing, c.clients)
	const limit = 8192
	stride := (b.N + limit - 1) / limit
	first, total := make([]time.Duration, 0, min(limit, b.N)), make([]time.Duration, 0, min(limit, b.N))
	ok := 0
	ctx := b.Context()
	call := func(i int) {
		start := time.Now()
		output, err := readBenchmarkStream(ctx, server, key.DisplayPrefix, body, start, marker, frames)
		wave[i] = timing{output, time.Since(start)}
		if err != nil {
			b.Error(err)
		}
	}
	before := db.Stats()
	var heapStart, heapEnd runtime.MemStats
	runtime.ReadMemStats(&heapStart)
	b.ReportAllocs()
	b.ResetTimer()
	cpuStart, haveStart := benchmarkCPUMicros()
	for base := 0; base < b.N; base += c.clients {
		n := min(c.clients, b.N-base)
		if n == 1 {
			call(0)
		} else {
			var ready, wg sync.WaitGroup
			ready.Add(n)
			start := make(chan struct{})
			var epoch time.Time
			for i := range n {
				wg.Go(func() {
					ready.Done()
					<-start
					if c.spacing != 0 {
						time.Sleep(time.Until(epoch.Add(time.Duration(i) * c.spacing)))
					}
					call(i)
				})
			}
			ready.Wait()
			epoch = time.Now()
			close(start)
			wg.Wait()
		}
		for _, t := range wave[:n] {
			if t.first == 0 {
				continue
			}
			if ok%stride == 0 {
				first = append(first, t.first)
				total = append(total, t.total)
			}
			ok++
		}
	}
	cpuEnd, haveEnd := benchmarkCPUMicros()
	b.StopTimer()
	runtime.ReadMemStats(&heapEnd)
	b.ReportMetric(float64(heapEnd.NumGC-heapStart.NumGC), "gc-cycles")
	b.ReportMetric(float64(heapEnd.PauseTotalNs-heapStart.PauseTotalNs)/1e3, "gc-pause-us")
	// Linux ru_maxrss is the high-water mark for the entire benchmark
	// process. Run one named case per process when comparing this value.
	var rss syscall.Rusage
	if runtime.GOOS == "linux" && syscall.Getrusage(syscall.RUSAGE_SELF, &rss) == nil {
		b.ReportMetric(float64(rss.Maxrss)/1024, "process-peak-MiB")
	}
	after := db.Stats()
	if ok == 0 || (c.clients == 1 && ok != b.N) {
		b.Fatalf("success=%d offered=%d", ok, b.N)
	}
	loopbackCase{}.checkLogs(b, app.store, ok, calls.Load())
	var billed int
	err := db.QueryRow(`SELECT COUNT(*) FROM request_logs WHERE http_status=200 AND actual_route_alias='route-1'
		AND usage_quality='real' AND input_tokens=12 AND output_tokens=1 AND cost_nano=17`).Scan(&billed)
	if err != nil || billed != ok {
		b.Fatalf("billed=%d success=%d err=%v", billed, ok, err)
	}
	checkBenchmarkRefusals(b, app, b.N-ok)
	b.ReportMetric(float64(peak.Load()), "upstream-peak")
	b.ReportMetric(float64(ok), "ok")
	b.ReportMetric(float64(b.N-ok), "capacity503")
	b.ReportMetric(float64(ok)/b.Elapsed().Seconds(), "ok/s")
	if haveStart && haveEnd {
		b.ReportMetric(float64(cpuEnd-cpuStart)/float64(b.N), "cpu-us/op")
		b.ReportMetric(float64(cpuEnd-cpuStart)/float64(ok), "cpu-us/ok")
	}
	b.ReportMetric(float64(after.WaitCount-before.WaitCount)/float64(b.N), "db-waits/op")
	b.ReportMetric(float64(after.WaitDuration-before.WaitDuration)/1e3/float64(b.N), "db-wait-us/op")
	for label, samples := range map[string][]time.Duration{"first-p95-us": first, "total-p95-us": total} {
		slices.Sort(samples)
		b.ReportMetric(float64(samples[(len(samples)*95+99)/100-1])/1e3, label)
	}
}

// A zero duration with no error is reserved for explicit capacity refusals.
func readBenchmarkStream(ctx context.Context, server *httptest.Server, key, body string, start time.Time, marker []byte, frames int) (time.Duration, error) {
	resp, err := postLoopbackChat(ctx, server, key, body)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == 503 {
		raw, err := io.ReadAll(resp.Body)
		if err == nil && resp.Header.Get("Retry-After") == "1" && memoryResponseCode(raw) == "request_capacity_unavailable" {
			return 0, nil
		}
	}
	if resp.StatusCode != 200 {
		return 0, fmt.Errorf("unexpected status %d", resp.StatusCode)
	}
	scan := bufio.NewScanner(resp.Body)
	var first time.Duration
	seen, stop, done := 0, false, false
	for scan.Scan() {
		line := scan.Bytes()
		if !bytes.HasPrefix(line, []byte("data: ")) {
			continue
		}
		switch {
		case !stop && bytes.Contains(line, marker):
			if seen == 0 {
				first = time.Since(start)
			}
			seen++
		case seen == frames && !stop && bytes.Contains(line, []byte(`"finish_reason":"stop"`)):
			stop = true
		case stop && !done && bytes.Equal(line, []byte("data: [DONE]")):
			done = true
		default:
			return 0, fmt.Errorf("unexpected data after %d text frames", seen)
		}
	}
	if scan.Err() != nil || !done {
		return 0, fmt.Errorf("incomplete stream: frames=%d err=%v", seen, scan.Err())
	}
	return first, nil
}

func BenchmarkChatStages(b *testing.B) {
	app, key, group := loopbackApp(b, http.NotFoundHandler())
	ctx := b.Context()
	// A failed settings read falls back to the default. Use a distinct value
	// so that silently skipping the lookup cannot pass as an optimization.
	const timeout = 137
	if err := app.store.PutSetting(ctx, "timeouts", effectiveTimeoutSettings(map[string]int{"request_body": timeout})); err != nil {
		b.Fatal(err)
	}
	b.Run("Auth", func(b *testing.B) {
		for b.Loop() {
			got, err := app.store.AuthenticateKey(ctx, key.DisplayPrefix)
			if err != nil || got.ID != key.ID {
				b.Fatalf("wrong key or authentication error: %v", err)
			}
		}
	})
	b.Run("Timeout", func(b *testing.B) {
		for b.Loop() {
			if app.requestBodyTimeoutSeconds(ctx) != timeout {
				b.Fatal("unexpected timeout")
			}
		}
	})
	for _, size := range []struct {
		name  string
		bytes int
	}{{"Small", 0}, {"128KiB", 128 << 10}, {"1MiB", 1 << 20}} {
		body, prompt := chatPayload(size.bytes)
		raw := []byte(body)
		b.Run("Read/"+size.name, func(b *testing.B) {
			r := httptest.NewRequestWithContext(ctx, "POST", loopbackEndpoint, strings.NewReader(body))
			w := httptest.NewRecorder()
			b.SetBytes(int64(len(raw)))
			for b.Loop() {
				r.Body = io.NopCloser(strings.NewReader(body))
				got, ticket, ok := app.readPublicUpload(w, r, maxPublicChatRequestBytes)
				if !ok {
					b.Fatalf("upload rejected: HTTP %d", w.Code)
				}
				ticket.Release()
				if len(got) != len(raw) {
					b.Fatal("incomplete upload")
				}
			}
		})
		b.Run("Validate/"+size.name, func(b *testing.B) {
			b.SetBytes(int64(len(raw)))
			for b.Loop() {
				if _, err := admission.EstimateJSON(raw, admission.Chat, 0); err != nil {
					b.Fatal(err)
				}
				got, err := ValidateChatRequest(raw)
				if err != nil || len(got.Messages) != 1 || got.Messages[0].Content != prompt {
					b.Fatalf("invalid decoded prompt: %v", err)
				}
			}
		})
		b.Run("Build/"+size.name, func(b *testing.B) {
			in, err := ValidateChatRequest(raw)
			if err != nil {
				b.Fatal(err)
			}
			adapter := NewOpenAIAdapter()
			b.SetBytes(int64(len(raw)))
			for b.Loop() {
				req, _, err := adapter.BuildChatRequest(ctx, group.Routes[0], in)
				if err != nil {
					b.Fatal(err)
				}
				req.Body.Close()
				if req.ContentLength <= int64(len(prompt)) {
					b.Fatal("incomplete request")
				}
			}
		})
	}
}

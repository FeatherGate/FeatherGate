package app

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type loopbackCase struct {
	stream, tool, usage bool
	usageEvery          time.Duration
	primaryStatus       int
	clients             int
}

func BenchmarkGatewayLoopback(b *testing.B) {
	clients := 4
	if raw := os.Getenv("GATEWAY_BENCH_CLIENTS"); raw != "" {
		var err error
		if clients, err = strconv.Atoi(raw); err != nil || clients < 1 || clients > 100 {
			b.Fatal("GATEWAY_BENCH_CLIENTS must be between 1 and 100")
		}
	}
	for _, tc := range []struct {
		name     string
		workload loopbackCase
	}{
		{"JSON", loopbackCase{clients: 1}},
		{"SSE", loopbackCase{clients: 1, stream: true}},
		{"ToolSSE", loopbackCase{clients: 1, stream: true, tool: true}},
		{"Failover429", loopbackCase{clients: 1, primaryStatus: 429}},
		{"Failover502", loopbackCase{clients: 1, primaryStatus: 502}},
		{fmt.Sprintf("JSONConcurrent/clients=%d", clients), loopbackCase{clients: clients}},
		{fmt.Sprintf("SSEConcurrent/clients=%d", clients), loopbackCase{clients: clients, stream: true}},
		{fmt.Sprintf("SSEWithUsage/clients=%d", clients), loopbackCase{clients: clients, stream: true, usage: true}},
		{fmt.Sprintf("SSEWithUsage50Hz/clients=%d", clients), loopbackCase{clients: clients, stream: true, usage: true, usageEvery: 20 * time.Millisecond}},
	} {
		b.Run(tc.name, tc.workload.run)
	}
}

const loopbackEndpoint = "/v1/chat/completions"

func loopbackApp(tb testing.TB, handler http.Handler) (*Server, DownstreamKey, ModelGroup) {
	tb.Helper()
	store, err := OpenStore(filepath.Join(tb.TempDir(), "gateway.db"))
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { store.Close() })
	upstream := httptest.NewServer(handler)
	tb.Cleanup(upstream.Close)
	key, group := seedGateway(tb, store, upstream.URL+"/one/v1", upstream.URL+"/two/v1")
	app := testServer(tb, store)
	if b, benchmark := tb.(*testing.B); benchmark {
		if raw := os.Getenv("GATEWAY_BENCH_MEMORY_MIB"); raw != "" {
			mib, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || mib < 0 || mib > (1<<63-1)>>20 {
				b.Fatal("GATEWAY_BENCH_MEMORY_MIB must be a non-negative integer representable in bytes")
			}
			app.memory.SetLimit(mib)
		}
		// The downstream server closes first, including any handlers still
		// finishing after their final response bytes reached the client.
		b.Cleanup(func() {
			s := app.memory.Snapshot()
			if s.Active != 0 || s.Waiting != 0 || s.HeldBytes != 0 || s.ReservedBytes != 0 || s.QueueBytes != 0 {
				b.Errorf("outstanding memory reservations: %+v", s)
			}
			b.ReportMetric(float64(s.LimitBytes)/(1<<20), "limit-MiB")
			b.ReportMetric(float64(s.PeakBytes)/(1<<20), "peak-committed-MiB")
			b.ReportMetric(float64(s.PeakActive), "peak-active")
			b.ReportMetric(float64(s.PeakWaiting), "peak-waiting")
			b.ReportMetric(float64(s.Waited), "waited")
			b.ReportMetric(float64(s.PressureGC), "pressure-gc")
			b.ReportMetric(float64(store.logWriter.waits.Load())/float64(b.N), "log-write-waits/op")
			b.ReportMetric(float64(store.logWriter.waitNS.Load())/1e3/float64(b.N), "log-write-wait-us/op")
			b.ReportMetric(float64(s.TimedOut), "expired")
			b.ReportMetric(float64(s.WaitMicros)/float64(b.N), "wait-us/op")
		})
	}
	// Permit only this test's listener. All other hosts, including IP literals,
	// must fail before the gateway can issue a DNS query or dial.
	if err := app.gateway.setTrustedLoopbackUpstreams(upstream.Listener.Addr().String()); err != nil {
		tb.Fatal(err)
	}
	app.gateway.lookupNetIP = func(context.Context, string, string) ([]netip.Addr, error) {
		return nil, fmt.Errorf("unexpected upstream outside loopback fixture")
	}
	return app, key, group
}

func loopbackServer(tb testing.TB, handler http.Handler) *httptest.Server {
	server := httptest.NewServer(handler)
	tb.Cleanup(server.Close)
	server.Client().Timeout = 15 * time.Second
	server.Client().CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return server
}

func postLoopbackChat(ctx context.Context, server *httptest.Server, key, body string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+loopbackEndpoint, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Host = "api.example.invalid"
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	return server.Client().Do(req)
}

func (c loopbackCase) upstream(calls *atomic.Int64, modelField string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Contains(body, []byte(modelField)) || (c.tool && !bytes.Contains(body, []byte(`"name":"read"`))) {
			w.WriteHeader(400)
			return
		}
		if c.primaryStatus != 0 && strings.HasPrefix(r.URL.Path, "/one/") {
			w.WriteHeader(c.primaryStatus)
			return
		}
		if !c.stream {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"x"},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":1}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if c.tool {
			idleFixtureFrame(w, diagnosticFinish)
		} else {
			idleFixtureFrame(w, idleTextChunk)
			idleFixtureFrame(w, idleFinishChunk)
		}
		idleFixtureFrame(w, "[DONE]")
	}
}

// Time the first visible text or tool call at the client. Headers, comments,
// and the final [DONE] marker alone do not constitute a successful response.
func (c loopbackCase) call(ctx context.Context, server *httptest.Server, key string, started time.Time) (first time.Duration, rejected bool, err error) {
	body := `{"model":"general-chat","messages":[{"role":"user","content":"hello"}]}`
	marker := []byte(`"content":"x"`)
	if c.tool {
		body = `{"model":"general-chat","stream":true,"messages":[{"role":"user","content":"hello"}],"tools":[{"type":"function","function":{"name":"read","parameters":{"type":"object"}}}]}`
		marker = []byte(`"id":"call-1"`)
	} else if c.stream {
		body = keepAliveChatBody
	}
	resp, err := postLoopbackChat(ctx, server, key, body)
	if err != nil {
		return 0, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == 503 && c.clients > 1 {
		raw, err := io.ReadAll(resp.Body)
		if err == nil && resp.Header.Get("Retry-After") == "1" && memoryResponseCode(raw) == "request_capacity_unavailable" {
			return 0, true, nil
		}
	}
	if resp.StatusCode != 200 {
		return 0, false, fmt.Errorf("unexpected response status %d", resp.StatusCode)
	}
	scanner := bufio.NewScanner(resp.Body)
	done := false
	for scanner.Scan() {
		line := scanner.Bytes()
		if first == 0 && bytes.Contains(line, marker) {
			first = time.Since(started)
		}
		if bytes.Equal(line, []byte("data: [DONE]")) {
			done = true
		}
	}
	if scanner.Err() != nil || first == 0 || done != c.stream {
		return 0, false, fmt.Errorf("incomplete response: output=%t done=%t read_error=%t", first > 0, done, scanner.Err() != nil)
	}
	return first, false, nil
}

// BenchmarkDirectLoopback sends the same client requests straight to the mock.
// With no gateway in the middle, the server receives the original model alias.
func BenchmarkDirectLoopback(b *testing.B) {
	for _, name := range []string{"JSON", "SSE"} {
		b.Run(name, func(b *testing.B) {
			c := loopbackCase{clients: 1, stream: name == "SSE"}
			var calls atomic.Int64
			server := loopbackServer(b, c.upstream(&calls, `"model":"general-chat"`))
			stride, total, first := loopbackSamples(b.N)
			ctx := b.Context()
			b.ResetTimer()
			for i := range b.N {
				start := time.Now()
				output, limited, err := c.call(ctx, server, "synthetic", start)
				elapsed := time.Since(start)
				if err != nil || limited {
					b.Fatalf("direct call limited=%v err=%v", limited, err)
				}
				if i%stride == 0 {
					total[i/stride], first[i/stride] = elapsed.Nanoseconds(), output.Nanoseconds()
				}
			}
			b.StopTimer()
			if calls.Load() != int64(b.N) {
				b.Fatalf("direct calls=%d want=%d", calls.Load(), b.N)
			}
			c.reportLatency(b, total, first)
		})
	}
}

// Bound sample storage independently of the benchmark duration.
func loopbackSamples(count int) (stride int, total, first []int64) {
	const limit = 8192
	stride = (count + limit - 1) / limit
	n := (count + stride - 1) / stride
	return stride, make([]int64, n), make([]int64, n)
}

func (c loopbackCase) run(b *testing.B) {
	var calls, success, rejected atomic.Int64
	app, key, group := loopbackApp(b, c.upstream(&calls, `"model":"upstream-model"`))
	store := app.store
	server := loopbackServer(b, app.Handler())

	// Successful completions receive consecutive indices across all workers.
	stride, total, first := loopbackSamples(b.N)
	ctx := b.Context()
	query, err := ParseUsageQuery(nil, time.Now().Add(time.Hour), store.shanghai)
	if err != nil {
		b.Fatal(err)
	}
	var workers, reader sync.WaitGroup
	stop := make(chan struct{})
	reads := 0
	b.ReportAllocs()
	b.ResetTimer()
	if c.usage {
		reader.Go(func() {
			// Compare the uncapped reader with a fixed offered frequency.
			// Faster requests can otherwise allow many more analytics scans.
			var tick <-chan time.Time
			if c.usageEvery > 0 {
				ticker := time.NewTicker(c.usageEvery)
				defer ticker.Stop()
				tick = ticker.C
			}
			for {
				if _, err := store.UsageAnalytics(ctx, query); err != nil {
					b.Error(err)
					return
				}
				reads++
				if tick != nil {
					select {
					case <-stop:
						return
					case <-tick:
						// Check stop again if the tick and shutdown raced.
					}
				}
				select {
				case <-stop:
					return
				default:
				}
			}
		})
	}
	for client := range min(b.N, c.clients) {
		workers.Go(func() {
			for i := client; i < b.N; i += c.clients {
				// A serial failover case must actually hit both routes every time.
				if c.primaryStatus != 0 {
					app.gateway.cooldowns.success(group.Routes[0].ID)
				}
				start := time.Now()
				output, limited, err := c.call(ctx, server, key.DisplayPrefix, start)
				duration := time.Since(start)
				if err != nil {
					b.Error(err)
					return
				}
				if limited {
					rejected.Add(1)
					continue
				}
				index := int(success.Add(1)) - 1
				if index%stride == 0 {
					total[index/stride] = duration.Nanoseconds()
					first[index/stride] = output.Nanoseconds()
				}
			}
		})
	}
	workers.Wait()
	close(stop)
	reader.Wait()
	b.StopTimer()

	ok := int(success.Load())
	if ok == 0 || ok+int(rejected.Load()) != b.N {
		b.Fatalf("success=%d rejected=%d offered=%d", ok, rejected.Load(), b.N)
	}
	c.checkLogs(b, store, ok, calls.Load())
	checkBenchmarkRefusals(b, app, int(rejected.Load()))
	b.ReportMetric(float64(ok)/b.Elapsed().Seconds(), "ok/s")
	b.ReportMetric(float64(ok)*100/float64(b.N), "success%")
	b.ReportMetric(float64(rejected.Load())*100/float64(b.N), "capacity503%")
	if c.usage {
		b.ReportMetric(float64(reads), "usage-queries")
		b.ReportMetric(float64(reads)/b.Elapsed().Seconds(), "usage-queries/s")
	}
	n := (ok + stride - 1) / stride
	c.reportLatency(b, total[:n], first[:n])
}

func (c loopbackCase) reportLatency(b *testing.B, total, first []int64) {
	n := len(total)
	report := func(name string, samples []int64) {
		slices.Sort(samples)
		for _, p := range []int{50, 95, 99} {
			b.ReportMetric(float64(samples[(n*p+99)/100-1])/1e3, fmt.Sprintf("%s-p%d-us", name, p))
		}
	}
	report("total", total)
	if c.stream {
		report("first", first)
	}
}

func checkBenchmarkRefusals(b *testing.B, app *Server, rejected int) {
	b.Helper()
	s := app.memory.Snapshot()
	if int(s.Rejected) != rejected || s.TimedOut > s.Rejected || s.TooLarge != 0 || s.Canceled != 0 {
		b.Fatalf("HTTP capacity refusals=%d admission=%+v", rejected, s)
	}
}

func (c loopbackCase) checkLogs(b *testing.B, store *Store, ok int, calls int64) {
	b.Helper()
	var logs, passed, fallbacks, attempts, telemetry, contents int
	err := store.DB().QueryRow(`SELECT count(*),sum(success),sum(fallback_count),sum(json_array_length(attempts_json)),
 (SELECT count(*) FROM request_telemetry), (SELECT count(*) FROM request_contents) FROM request_logs`).Scan(&logs, &passed, &fallbacks, &attempts, &telemetry, &contents)
	if err != nil {
		b.Fatal(err)
	}
	wantFallbacks := 0
	if c.primaryStatus != 0 {
		wantFallbacks = ok
	}
	if logs != ok || passed != ok || telemetry != ok || contents != 0 || fallbacks != wantFallbacks || attempts != ok+wantFallbacks || int64(attempts) != calls {
		b.Fatalf("success=%d logs=%d passed=%d telemetry=%d contents=%d fallbacks=%d attempts=%d calls=%d", ok, logs, passed, telemetry, contents, fallbacks, attempts, calls)
	}
	b.ReportMetric(float64(fallbacks)/float64(b.N), "fallbacks/op")
	b.ReportMetric(float64(calls)/float64(b.N), "upstream/op")
}

// Cancel only once text has crossed the real downstream connection. A
// successful HTTP status alone would hide a replay or a missing final log.
func TestGatewayLoopbackCancelAfterText(t *testing.T) {
	var calls atomic.Int32
	stopped := make(chan struct{})
	release := make(chan struct{})
	app, key, _ := loopbackApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if calls.Add(1) != 1 {
			w.WriteHeader(502)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		idleFixtureFrame(w, idleTextChunk)
		select {
		case <-r.Context().Done():
			close(stopped)
		case <-release:
		}
	}))
	finished := make(chan struct{})
	server := loopbackServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(finished)
		app.Handler().ServeHTTP(w, r)
	}))
	t.Cleanup(func() { close(release) })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	resp, err := postLoopbackChat(ctx, server, key.DisplayPrefix, keepAliveChatBody)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	if err != nil || !strings.Contains(line, `"content":"x"`) {
		t.Fatal("expected a visible text frame before cancellation")
	}
	cancel()
	awaitKeepAliveHandler(t, finished)
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("upstream context was not canceled")
	}
	item := telemetryLog(t, app.store, loopbackEndpoint, resp.Header.Get("X-Request-ID"))
	assertStreamTelemetry(t, item, "native_stream", "client_canceled", 200, true, true)
	attempts, _ := item["attempts"].([]any)
	if calls.Load() != 1 || len(attempts) != 1 || item["success"] != false || item["fallback_count"] != 0 || item["final_error"] != "downstream_closed" {
		t.Fatalf("calls=%d attempts=%d success=%v fallbacks=%v error=%v", calls.Load(), len(attempts), item["success"], item["fallback_count"], item["final_error"])
	}
}

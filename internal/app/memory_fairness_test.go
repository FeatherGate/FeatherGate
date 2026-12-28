package app

import (
	"crypto/sha256"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Run one wave in a fresh process (-benchtime=1x). Set
// GATEWAY_BENCH_MEMORY_MIB to 205 or 410 and GOMEMLIMIT to 80% of that
// target. Compare only samples reporting full-wave=1: all four large calls
// reached the upstream and were held before the first response headers.
func BenchmarkMemoryFairness(b *testing.B) {
	for _, tc := range []memoryWorkload{
		{name: "Single", size: 4 << 20, large: 4, small: 20},
		{name: "History", size: 4 << 20, pairs: 10000, large: 4, small: 20},
		{name: "Dense", size: 4 << 20, pairs: 12500, large: 4, small: 20},
	} {
		b.Run(tc.name, tc.fairness)
	}
}

func (c memoryWorkload) fairness(b *testing.B) {
	if b.N != 1 {
		b.Skip("use -benchtime=1x and start a new test process for each sample")
	}
	requests, frames := c.requests(b)
	var entered, upstream atomic.Int64
	all, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	app, key, _ := loopbackApp(b, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstream.Add(1)
		h := sha256.New()
		n, err := io.Copy(h, r.Body)
		frame, ok := frames[string(h.Sum(nil))]
		if err != nil || !ok || r.URL.Path != "/one"+loopbackEndpoint {
			b.Errorf("unexpected upstream request: path=%s bytes=%d valid=%t err=%v", r.URL.Path, n, ok, err)
			w.WriteHeader(400)
			return
		}
		if n >= int64(c.size) {
			if entered.Add(1) == int64(c.large) {
				close(all)
			}
			// No response headers until every probe has completed or been refused.
			select {
			case <-r.Context().Done():
				b.Error("large request canceled before release")
				return
			case <-release:
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, diagnosticSSE(frame, idleFinishChunk, openAIContractUsage, "[DONE]"))
	}))
	db := app.store.DB()
	if _, err := db.ExecContext(b.Context(), `UPDATE routes SET cost_type='paid',input_price_nano=1000000,output_price_nano=5000000`); err != nil {
		b.Fatal(err)
	}
	server := loopbackServer(b, app.Handler())

	// Separate launch from join: the large and small groups overlap, but
	// arrivals within a group start from the same barrier.
	launch := func(group []memoryRequest) func() memoryResults {
		var ready, done sync.WaitGroup
		ready.Add(len(group))
		start := make(chan struct{})
		results := make([]memoryResult, len(group))
		for i, q := range group {
			done.Go(func() {
				ready.Done()
				<-start
				at := time.Now()
				status, err := q.send(server, key.DisplayPrefix, false, false, nil)
				results[i] = memoryResult{status, time.Since(at)}
				if err != nil {
					b.Errorf("request %d: %v", i, err)
				}
			})
		}
		ready.Wait()
		close(start)
		return func() memoryResults {
			done.Wait()
			var out memoryResults
			for _, r := range results {
				out.add(r.status, r.elapsed)
			}
			return out
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	finishLarge := launch(requests[:c.large])
	// Leave part of the admission wait window for a large client that
	// cannot start until one of the other large clients has drained.
	select {
	case <-all:
	case <-time.After(time.Second):
	}
	// If an upload finishes just after the cut-off, give it a sampling
	// period too. No held call is released while probes are running.
	held := entered.Load()
	for {
		time.Sleep(250 * time.Millisecond)
		if now := entered.Load(); now != held {
			held = now
			continue
		}
		break
	}
	initial := app.memory.Snapshot()
	started := time.Now()
	small := launch(requests[c.large:])()
	elapsed := time.Since(started)
	during := app.memory.Snapshot()
	resume()
	large := finishLarge()
	b.StopTimer()

	large.report(b, "large-")
	small.report(b, "small-")
	b.ReportMetric(float64(held), "large-held")
	b.ReportMetric(float64(boolInt(held == int64(c.large))), "full-wave")
	b.ReportMetric(float64(elapsed)/1e3, "small-wave-us")
	b.ReportMetric(initial.Pressure, "initial-pressure-pct")
	b.ReportMetric(during.Pressure, "after-small-pressure-pct")
	b.ReportMetric(float64(initial.CommittedBytes)/(1<<20), "initial-committed-MiB")
	b.ReportMetric(float64(initial.HeldBytes)/(1<<20), "initial-held-MiB")
	b.ReportMetric(float64(initial.ReservedBytes)/(1<<20), "initial-reserved-MiB")
	b.ReportMetric(float64(initial.WorkingBytes)/(1<<20), "initial-working-MiB")
	b.ReportMetric(float64(initial.RSSBytes)/(1<<20), "initial-rss-MiB")
	// With a large arrival still pending, the global counter deltas
	// could include it; don't attribute them solely to the small clients.
	if held == int64(c.large) {
		b.ReportMetric(float64(during.TimedOut-initial.TimedOut), "small-expired")
		b.ReportMetric(float64(during.Waited-initial.Waited), "small-waited")
	}
	ok := len(large.times) + len(small.times)
	last := app.memory.Snapshot()
	if last.Rejected != uint64(large.capacity+small.capacity) || last.TooLarge != uint64(large.tooLarge+small.tooLarge) || int(entered.Load()) != len(large.times) {
		b.Fatalf("unexpected admission or upstream counts: %+v", last)
	}
	var logs, valid, contents int
	err := db.QueryRowContext(b.Context(), `SELECT count(*),count(*) FILTER(WHERE success=1 AND http_status=200
        AND actual_route_alias='route-1' AND fallback_count=0 AND json_array_length(attempts_json)=1
        AND usage_quality='real' AND input_tokens=17 AND output_tokens=3 AND cost_nano=32
        AND t.endpoint=? AND t.stream_outcome='complete'), (SELECT count(*) FROM request_contents)
        FROM request_logs l LEFT JOIN request_telemetry t ON t.request_id=l.id`, loopbackEndpoint).Scan(&logs, &valid, &contents)
	if err != nil || logs != ok || valid != ok || contents != 0 || upstream.Load() != int64(ok) {
		b.Fatalf("success=%d upstream=%d logs=%d valid=%d contents=%d err=%v", ok, upstream.Load(), logs, valid, contents, err)
	}
}

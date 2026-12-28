package app

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// This is a retention experiment, not a timer benchmark. Stop at the same
// two points in eight real requests and collect after GC. Both loopback peers
// live in this process. Keep the fixture portable across gateway versions.
func TestGatewayHeapCheckpoints(t *testing.T) {
	if os.Getenv("GATEWAY_HEAP_CHECKPOINTS") != "1" {
		t.Skip("set GATEWAY_HEAP_CHECKPOINTS=1 to measure live heap")
	}
	for _, tc := range []struct {
		name          string
		input, output int
		save          bool
	}{
		{"short", 5, 0, false},
		{"input128k", 128 << 10, 0, false},
		{"input1m", 1 << 20, 0, false},
		{"input1m_saving", 1 << 20, 0, true},
		{"output1m", 5, 1 << 20, false},
		{"output1m_saving", 5, 1 << 20, true},
	} {
		t.Run(tc.name, func(t *testing.T) { measureGatewayHeap(t, tc.input, tc.output, tc.save, 8, 0) })
	}
	t.Run("header512k", func(t *testing.T) { measureGatewayHeap(t, 5, 0, false, 8, 512<<10) })
	if os.Getenv("GATEWAY_HEAP_100_STREAMS") == "1" {
		t.Run("parallel100", func(t *testing.T) { measureGatewayHeap(t, 5, 128<<10, false, 100, 0) })
	}
}

func measureGatewayHeap(t *testing.T, inputSize, outputSize int, save bool, parallel, headerSize int) {
	const blockSize = 16 << 10
	body := strings.Replace(keepAliveChatBody, "hello", strings.Repeat("x", inputSize), 1)
	block := `{"choices":[{"index":0,"delta":{"content":"` + strings.Repeat("w", blockSize) + `"}}]}`
	signature := strings.Repeat("s", headerSize)
	entered, streamed := make(chan struct{}, parallel), make(chan struct{}, parallel)
	start, finish := make(chan struct{}), make(chan struct{})
	releaseStart := sync.OnceFunc(func() { close(start) })
	releaseFinish := sync.OnceFunc(func() { close(finish) })
	app, k, _ := loopbackApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case entered <- struct{}{}:
		case <-r.Context().Done():
			return
		}
		select {
		case <-start:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if headerSize != 0 {
			idleFixtureFrame(w, `{"choices":[{"index":0,"delta":{"role":"assistant","thought_signature":"`+signature+`"}}]}`)
		}
		for range outputSize / blockSize {
			idleFixtureFrame(w, block)
		}
		idleFixtureFrame(w, strings.Replace(idleTextChunk, `"x"`, `"tail"`, 1))
		select {
		case <-finish:
		case <-r.Context().Done():
			return
		}
		idleFixtureFrame(w, idleFinishChunk)
		idleFixtureFrame(w, openAIContractUsage)
		idleFixtureFrame(w, "[DONE]")
	}))
	ctx := t.Context()
	if save {
		if _, err := app.store.DB().ExecContext(ctx, "UPDATE downstream_keys SET save_content=1"); err != nil {
			t.Fatal(err)
		}
	}
	gw := loopbackServer(t, app.Handler())
	gw.Client().Timeout = 45 * time.Second
	var workers sync.WaitGroup
	defer workers.Wait()
	defer releaseFinish()
	defer releaseStart()
	await := func(ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(10 * time.Second):
			t.Fatal("checkpoint timed out")
		}
	}
	sample := func() runtime.MemStats {
		runtime.GC()
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m
	}
	before := sample()
	for range parallel {
		workers.Go(func() {
			resp, err := postLoopbackChat(ctx, gw, k.DisplayPrefix, body)
			if err != nil {
				t.Error(err)
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Errorf("status %d", resp.StatusCode)
				return
			}
			scanner := bufio.NewScanner(resp.Body)
			if headerSize > 0 {
				scanner.Buffer(nil, headerSize+4096)
			}
			headers := 0
			sent, term, marker := 0, 0, false
			for scanner.Scan() {
				line := scanner.Text()
				if line == "data: [DONE]" {
					term++
					continue
				}
				payload, ok := strings.CutPrefix(line, "data: ")
				if !ok {
					continue
				}
				var chunk struct {
					Choices []struct {
						Delta struct {
							Content   string
							Signature string `json:"thought_signature"`
						}
					}
				}
				if json.Unmarshal([]byte(payload), &chunk) != nil {
					t.Error("invalid data")
					return
				}
				for _, choice := range chunk.Choices {
					if choice.Delta.Signature != "" {
						if choice.Delta.Signature != signature || marker || sent != 0 {
							t.Error("changed or reordered leading signature")
							return
						}
						headers++
					}
					part := choice.Delta.Content
					switch {
					case part == "":
					case part == "tail" && !marker && sent == outputSize:
						marker = true
						streamed <- struct{}{}
					case !marker && len(part) == blockSize && strings.Count(part, "w") == blockSize:
						sent += len(part)
					default:
						t.Error("output changed")
						return
					}
				}
			}
			if !marker || term != 1 || headers != boolInt(headerSize != 0) || scanner.Err() != nil {
				t.Error("incomplete output")
			}
		})
		await(entered)
	}
	held := sample()
	inUse := app.store.DB().Stats().InUse
	releaseStart()
	for range parallel {
		await(streamed)
	}
	tail := sample()
	releaseFinish()
	workers.Wait()
	var rows, contents, truncated int
	if err := app.store.DB().QueryRow(`SELECT count(*),(SELECT count(*) FROM request_contents),
  (SELECT count(*) FROM request_contents WHERE truncated=1)
  FROM request_logs WHERE success=1 AND input_tokens=17 AND output_tokens=3 AND fallback_count=0`).Scan(&rows, &contents, &truncated); err != nil {
		t.Fatal(err)
	}
	if rows != parallel || contents != parallel*boolInt(save) || truncated != parallel*boolInt(save && (inputSize >= 1<<20 || outputSize >= 1<<20)) {
		t.Fatalf("logs=%d contents=%d truncated=%d", rows, contents, truncated)
	}
	t.Logf("heap parallel=%d held_bytes=%d tail_bytes=%d allocated_to_held=%d allocated_to_tail=%d db_in_use=%d", parallel,
		int64(held.HeapAlloc)-int64(before.HeapAlloc), int64(tail.HeapAlloc)-int64(before.HeapAlloc),
		held.TotalAlloc-before.TotalAlloc, tail.TotalAlloc-before.TotalAlloc, inUse)
}

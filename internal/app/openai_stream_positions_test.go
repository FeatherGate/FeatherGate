package app

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

// Exercise the executor as well as the decoder. A 200 response can still be
// truncated, or silently come from the backup after rejecting a preamble.
func TestOpenAIStreamContractFramePositions(t *testing.T) {
	const first = `{"choices":[{"index":0,"delta":{"content":"first"}}]}`
	const second = `{"choices":[{"index":0,"delta":{"content":"second"}}]}`
	const finish = `{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`
	req := auditRequest(t, `{"model":"client","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hello"}]}`)
	store := testStore(t)
	type behavior int
	const (
		skipBeforeOutput behavior = iota
		keepInOrder
		generatedOutput
	)
	for _, tc := range []struct {
		name, event string
		kind        behavior
	}{
		{"no-delta", `{"choices":[{"index":0,"finish_reason":null}]}`, skipBeforeOutput},
		{"async-filter", `{"choices":[{"index":0,"finish_reason":null,"content_filter_results":{"hate":{"filtered":false}},"content_filter_offsets":{"check_offset":4,"start_offset":0,"end_offset":4}}]}`, skipBeforeOutput},
		{"empty-choices", `{"choices":[],"prompt_filter_results":[{"prompt_index":0}]}`, skipBeforeOutput},
		{"empty-delta", `{"choices":[{"index":0,"delta":{},"finish_reason":null}]}`, skipBeforeOutput},
		{"null-content", `{"choices":[{"index":0,"delta":{"content":null}}]}`, skipBeforeOutput},
		{"empty-reasoning", `{"choices":[{"index":0,"delta":{"content":null,"reasoning_content":""}}]}`, skipBeforeOutput},
		{"annotations", `{"choices":[{"index":0,"delta":{"content":null,"annotations":[]}}]}`, skipBeforeOutput},
		{"reasoning-details", `{"choices":[{"index":0,"delta":{"content":null,"reasoning_details":[]}}]}`, skipBeforeOutput},
		{"empty-function", `{"choices":[{"index":0,"delta":{"content":null,"function_call":{}}}]}`, skipBeforeOutput},
		{"object-arguments", `{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"name":"lookup","arguments":{"n":9007199254740993}}}]}}]}`, generatedOutput},
		{"numeric-id", `{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":42,"function":{"name":"lookup"}}]}}]}`, generatedOutput},
		{"bare-array", `{"choices":[]}`, skipBeforeOutput},
		{"empty-choice", `{"choices":[{}]}`, skipBeforeOutput},
		{"null-delta", `{"choices":[{"index":0,"delta":null}]}`, skipBeforeOutput},
		{"signed-reasoning", reasoningPrefix, keepInOrder},
		{"signature", `{"choices":[{"index":0,"delta":{"thought_signature":"preserve"}}]}`, keepInOrder},
		{"tool-signature", `{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"extra_content":{"signature":"preserve"}}]}}]}`, keepInOrder},
		{"future-extension", `{"choices":[{"delta":{"future":{"marker":7}},"vendor":{"n":9007199254740993}}]}`, keepInOrder},
		{"no-choices", `{"vendor":{"marker":"note"}}`, skipBeforeOutput},
		{"odd-fields", `{"choices":[{"index":"meta","delta":{"role":{},"tool_calls":false,"function_call":[]}}]}`, keepInOrder},
		{"unrecognized-usage", `{"choices":[],"usage":{"prompt_tokens":"invalid"}}`, skipBeforeOutput},
		{"empty-finish", `{"choices":[{"index":0,"finish_reason":""}]}`, skipBeforeOutput},
		{"empty-text-part", `{"choices":[{"index":0,"delta":{"content":[{"type":"text","text":""}]}}]}`, keepInOrder},
		{"empty-media-part", `{"choices":[{"index":0,"delta":{"content":[{"type":"image_url"}]}}]}`, keepInOrder},
		{"empty-audio", `{"choices":[{"index":0,"delta":{"audio":{"data":"","expires_at":123}}}]}`, keepInOrder},
		{"refusal-part", `{"choices":[{"index":0,"delta":{"content":[{"type":"refusal","refusal":"declined"}]}}]}`, generatedOutput},
	} {
		for slot, position := range []string{"before", "between", "after_text", "after_finish", "after_usage"} {
			t.Run(tc.name+"/"+position, func(t *testing.T) {
				events := []string{first, second, finish, openAIContractUsage}
				events = slices.Insert(events, slot, tc.event)
				var calls atomic.Int32
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					w.Header().Set("Content-Type", "text/event-stream")
					if strings.HasPrefix(r.URL.Path, "/backup/") {
						io.WriteString(w, diagnosticSSE(idleTextChunk, "[DONE]"))
						return
					}
					io.WriteString(w, diagnosticSSE(append(events, "[DONE]")...))
				}))
				defer up.Close()
				routes := []Route{diagnosticRoute(up.URL + "/primary"), diagnosticRoute(up.URL + "/backup")}
				routes[0].ID, routes[1].ID = 1, 2
				g := testServer(t, store).gateway
				defer g.CloseUpstreams()
				w := httptest.NewRecorder()
				route, usage, text, ttft, attempts, err := g.ExecuteStream(t.Context(), w, req, routes)
				if err != nil || route == nil || route.ID != 1 || text != "firstsecond" || calls.Load() != 1 || len(attempts) != 1 {
					t.Fatalf("wrong route or incomplete text: calls=%d text=%q err=%v", calls.Load(), text, err)
				}
				if value64(usage.InputTokens) != 17 || value64(usage.OutputTokens) != 3 || usage.Quality != "real" {
					t.Fatalf("lost real usage: %+v", usage)
				}
				ev := attempts[0].Diagnostics.Stream
				count := 2 + boolInt(tc.kind == generatedOutput)
				// Fresh output after a stop makes completion uncertain. Metadata never does.
				finished := tc.kind != generatedOutput || slot < 3
				if ttft == nil || ev == nil || ev.ProgressEvents != count || ev.OutputEvents != count || !ev.TerminalReceived ||
					!ev.UsageReceived || !ev.CompletionForwarded || ev.AllChoicesFinished != finished {
					t.Fatalf("bad completion or timing evidence: %+v", ev)
				}
				want := events
				if slot == 0 && tc.kind == skipBeforeOutput {
					want = events[1:]
				}
				checkOpenAIWire(t, w.Body.String(), want)
			})
		}
	}
}

// Compare every downstream frame, including its extensions and order.
// The only expected transformation here is the public model alias.
func checkOpenAIWire(t *testing.T, body string, want []string) {
	t.Helper()
	frames := strings.Split(body, "\n\n")
	if len(frames) != len(want)+2 || frames[len(want)] != "data: [DONE]" || frames[len(want)+1] != "" {
		t.Fatalf("wrong event count or terminal: %s", body)
	}
	for i, raw := range want {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &obj); err != nil {
			t.Fatal(err)
		}
		obj["model"] = json.RawMessage(`"client"`)
		expected, err := json.Marshal(obj)
		if err != nil || frames[i] != "data: "+string(expected) {
			t.Fatalf("frame %d differs: got %s want %s", i, frames[i], expected)
		}
	}
}

func TestOpenAIStreamContractStructuredOutput(t *testing.T) {
	for _, tc := range []struct {
		name, part, text          string
		visible, progress, output bool
	}{
		{"trimmed marker", `{"content":[{"type":" Text ","text":" first "},{"type":"output_text","text":"second"}]}`, " first second", true, true, true},
		{"mixed content", `{"content":[{"type":"text","text":"a"},{"type":"annotation","marker":"ignored"},{"type":"text","text":"b"}]}`, "ab", true, true, true},
		{"refusal part", `{"content":[{"type":"refusal","refusal":"blocked"}]}`, "", true, true, true},
		{"refusal object", `{"refusal":{"refusal":"blocked"}}`, "", true, true, true},
		{"audio header", `{"audio":{"id":"audio-1","data":""}}`, "", false, false, false},
		{"audio", `{"audio":{"data":"YQ=="}}`, "", false, false, true},
		{"image shell", `{"content":[{"type":"image_url"}]}`, "", false, false, false},
		{"image", `{"images":[{"type":"image_url","image_url":{"url":"data:image/png;base64,AA=="}}]}`, "", false, false, true},
		{"bad sibling", `{"content":"body","tool_calls":false}`, "body", true, true, true},
		{"structured empty", `{"content":[{},null,{"type":"text","text":""}]}`, "", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			part := inspectStreamPart([]byte(tc.part))
			if part.visible != tc.visible || part.progress() != tc.progress || part.output() != tc.output || part.text != tc.text {
				t.Fatalf("signals=%+v", part)
			}
		})
	}
}

func TestOpenAIStreamContractStructuralErrors(t *testing.T) {
	for _, tc := range []struct{ name, event, code string }{
		{"invalid_json", "{", "upstream_invalid_json"},
		{"null", "null", "upstream_invalid_response"},
		{"array", "[]", "upstream_invalid_response"},
		{"null_choices", `{"choices":null}`, "upstream_invalid_response"},
		{"object_choices", `{"choices":{}}`, "upstream_invalid_response"},
		{"null_choice", `{"choices":[null]}`, "upstream_invalid_response"},
		{"bad_sibling", `{"choices":[{"index":0,"delta":{"content":"discard"}},false]}`, "upstream_invalid_response"},
		{"bad_choice", `{"choices":[[]]}`, "upstream_invalid_response"},
		{"provider_error", `{"type":"error","choices":[]}`, "upstream_provider_error"},
		{"error_priority", `{"error":{"message":"denied"},"choices":null}`, "upstream_provider_error"},
	} {
		for slot, position := range []string{"before", "between", "after"} {
			t.Run(tc.name+"/"+position, func(t *testing.T) {
				events := []string{idleTextChunk, idleTextChunk, "[DONE]"}
				events = slices.Insert(events, slot, tc.event)
				d := NewOpenAIAdapter().NewStreamDecoder(Route{}, ChatRequest{Stream: true}, strings.NewReader(diagnosticSSE(events...)))
				progress := 0
				d.(StreamProgressReporter).SetProgressCallback(func() { progress++ })
				for range slot {
					readDiagnosticEvent(t, d)
				}
				data, text, _, valid, done, err := d.Next()
				if err == nil || valid || done || len(data) != 0 || text != "" || progress != slot || classifyDiagnostic(t.Context(), t.Context(), err, "stream").code != tc.code {
					t.Fatalf("invalid frame was forwarded, advanced progress or misclassified: %v", err)
				}
			})
		}
	}
}

func TestOpenAIStreamContractMetadataAndInjectedUsage(t *testing.T) {
	const withNote = `{"choices":[],"prompt_filter_results":[{"marker":"retain"}],"usage":{"prompt_tokens":22,"completion_tokens":4}}`
	const note = `{"choices":[],"prompt_filter_results":[{"marker":"retain"}]}`
	const signature = `{"choices":[{"index":0,"delta":{"thought_signature":"signed"}}]}`
	const badUsage = `{"choices":[],"usage":{"prompt_tokens":"unknown"}}`
	stream := diagnosticSSE(openAIContractUsage, signature, idleTextChunk, signature, withNote, badUsage, `{"choices":[]}`, idleFinishChunk, "[DONE]")
	route := diagnosticRoute("https://api.openai.com/v1") // in-memory decoder only
	d := NewOpenAIAdapter().NewStreamDecoder(route, ChatRequest{Stream: true, Model: "client"}, strings.NewReader(stream))
	var wire strings.Builder
	var latest *Usage
	for i := range 9 {
		data, _, u, _, done, err := d.Next()
		if err != nil || done != (i == 8) {
			t.Fatalf("event %d: done=%v err=%v", i, done, err)
		}
		if u != nil {
			latest = u
		}
		if i == 2 && (u == nil || value64(u.InputTokens) != 17) {
			t.Fatal("a leading annotation erased usage")
		}
		if len(data) > 0 {
			wire.WriteString("data: " + string(data) + "\n\n")
		}
	}
	if latest == nil || value64(latest.InputTokens) != 22 || value64(latest.OutputTokens) != 4 {
		t.Fatal("empty metadata replaced valid usage")
	}
	// The caller did not request usage. Strip injected fields, never annotations.
	checkOpenAIWire(t, wire.String()+"data: [DONE]\n\n", []string{signature, idleTextChunk, signature, note, `{"choices":[]}`, `{"choices":[]}`, idleFinishChunk})
}

type failSecondOpenAIFlush struct {
	*httptest.ResponseRecorder
	flushes int
}

func (w *failSecondOpenAIFlush) FlushError() error {
	w.flushes++
	if w.flushes == 2 {
		return io.ErrClosedPipe
	}
	return nil
}

func TestOpenAIStreamContractBufferedRoleDoesNotConfirmDelivery(t *testing.T) {
	const finished = `{"choices":[{"index":0,"delta":{"content":"first"},"finish_reason":"stop"}]}`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, diagnosticSSE(idleRoleChunk, finished, "[DONE]"))
	}))
	defer up.Close()
	routes := []Route{diagnosticRoute(up.URL), diagnosticRoute(up.URL + "/backup")}
	routes[0].ID, routes[1].ID = 1, 2
	g := testServer(t, testStore(t)).gateway
	defer g.CloseUpstreams()
	w := &failSecondOpenAIFlush{ResponseRecorder: httptest.NewRecorder()}
	_, _, _, _, attempts, err := g.ExecuteStream(t.Context(), w, idleTestRequest(t), routes)
	if err == nil || len(attempts) != 1 || w.flushes != 2 || !attempts[0].Diagnostics.Stream.AllChoicesFinished || attempts[0].Diagnostics.Stream.CompletionForwarded {
		t.Fatalf("role flush confirmed a failed answer: flushes=%d attempts=%+v err=%v", w.flushes, attempts, err)
	}
}

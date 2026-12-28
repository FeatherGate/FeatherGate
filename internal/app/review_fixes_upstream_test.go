package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestReviewUpstreamOpenAIStreamNamedErrorEventIsProviderError(t *testing.T) {
	const secret = "opaque-provider-credential"
	for _, tc := range []struct {
		name, stream, code, message string
	}{
		{"top-level fields", "event: error\ndata: {\"message\":\"quota exhausted\",\"type\":\"insufficient_quota\",\"code\":\"insufficient_quota\"}\n\n", "insufficient_quota", "quota exhausted"},
		{"credential in message", "event: error\ndata: {\"type\":\"server_error\",\"message\":\"No active auth; " + secret + "\"}\n\n", "server_error", "No active auth; [redacted]"},
		{"nested error object", "event: error\ndata: {\"error\":{\"code\":\"rate_limit_exceeded\",\"message\":\"slow down\"}}\n\n", "rate_limit_exceeded", "slow down"},
		{"plain text payload", "event: error\ndata: upstream failure\n\n", "unknown", ""},
		{"empty payload", "event: error\n\n", "unknown", ""},
		{"completion marker payload", "event: error\ndata: [DONE]\n\n", "unknown", ""},
		{"chunk-shaped payload", "event: error\ndata: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"private output\"}}]}\n\n", "unknown", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decoder := NewOpenAIAdapter().NewStreamDecoder(Route{ProviderAPIKey: secret}, ChatRequest{Model: "public-model"}, strings.NewReader(tc.stream))
			data, text, usage, valid, done, err := decoder.Next()
			var providerErr *providerStreamError
			if !errors.As(err, &providerErr) || valid || done || len(data) != 0 || text != "" || usage != nil {
				t.Fatalf("named error event was not reported as a provider error: data=%q text=%q usage=%+v valid=%v done=%v err=%v", data, text, usage, valid, done, err)
			}
			if providerErr.code != tc.code || providerErr.message != tc.message || providerErr.nonstream || err.Error() != "openai stream returned an error event" {
				t.Fatalf("provider error details: %+v err=%v", providerErr, err)
			}
			var attempt AttemptLog
			failAttempt(&attempt, context.Background(), nil, err, "first_event")
			d := attempt.Diagnostics
			if d.ErrorCode != "upstream_provider_error" || d.ErrorStage != "first_event" || d.ErrorSource != "upstream" || d.ProviderErrorCode != tc.code || d.ProviderErrorMessage != tc.message || strings.Contains(attempt.SafeError, secret) {
				t.Fatalf("diagnostics=%+v safe=%q", d, attempt.SafeError)
			}
		})
	}
}

func TestReviewUpstreamOpenAIStreamOtherNamedEventsStillDecode(t *testing.T) {
	stream := "event: message\ndata: {\"id\":\"chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello\"}}]}\n\nevent: done\ndata: [DONE]\n\n"
	decoder := NewOpenAIAdapter().NewStreamDecoder(Route{}, ChatRequest{Model: "public-model"}, strings.NewReader(stream))
	data, text, _, valid, done, err := decoder.Next()
	if err != nil || !valid || done || text != "hello" || !strings.Contains(string(data), `"model":"public-model"`) {
		t.Fatalf("named non-error event: data=%s text=%q valid=%v done=%v err=%v", data, text, valid, done, err)
	}
	if _, _, _, valid, done, err = decoder.Next(); err != nil || valid || !done {
		t.Fatalf("named completion marker: valid=%v done=%v err=%v", valid, done, err)
	}
}

func TestReviewUpstreamNamedProviderErrorNeverTriggersMultimodalNonStreamRetry(t *testing.T) {
	const chunk = `{"id":"chunk","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"partial"}}]}`
	const topLevel = `{"message":"fixture provider failure","type":"invalid_request_error","code":"invalid_request"}`
	for _, tc := range []struct {
		name, media, payload, code, message string
		afterOutput                         bool
	}{
		{"image/top-level fields", "image", topLevel, "invalid_request", "fixture provider failure", false},
		{"audio/top-level fields", "audio", topLevel, "invalid_request", "fixture provider failure", false},
		{"mixed/nested error object", "mixed", `{"error":{"code":"rate_limit_exceeded","message":"fixture rate limit"}}`, "rate_limit_exceeded", "fixture rate limit", false},
		{"image/after committed output", "image", topLevel, "invalid_request", "fixture provider failure", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var streamCalls, nonstreamCalls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var input struct {
					Stream bool `json:"stream"`
				}
				_ = json.NewDecoder(r.Body).Decode(&input)
				if !input.Stream {
					// A wrongly retried request would succeed here and hide the provider error.
					nonstreamCalls.Add(1)
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"id":"retry","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"must not be requested"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`)
					return
				}
				streamCalls.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				if tc.afterOutput {
					_, _ = io.WriteString(w, "data: "+chunk+"\n\n")
				}
				_, _ = io.WriteString(w, "event: error\ndata: "+tc.payload+"\n\n")
			}))
			t.Cleanup(up.Close)

			g := testServer(t, testStore(t)).gateway
			w := httptest.NewRecorder()
			route, _, text, _, attempts, err := g.ExecuteStream(context.Background(), w, nativeMultimodalRequest(t, tc.media), []Route{nativeMultimodalRoute(up.URL)})
			if err == nil || streamCalls.Load() != 1 || nonstreamCalls.Load() != 0 || len(attempts) != 1 || (route != nil) != tc.afterOutput {
				t.Fatalf("stream=%d nonstream=%d route=%v attempts=%+v err=%v", streamCalls.Load(), nonstreamCalls.Load(), route, attempts, err)
			}
			wantStage := "first_event"
			if tc.afterOutput {
				wantStage = "stream"
			}
			d := attempts[0].Diagnostics
			if d.ErrorCode != "upstream_provider_error" || d.ErrorStage != wantStage || d.ProviderErrorCode != tc.code || d.ProviderErrorMessage != tc.message {
				t.Fatalf("provider error was misclassified: %+v", d)
			}
			body := w.Body.String()
			if strings.Contains(body, tc.message) {
				t.Fatalf("provider detail reached the public stream: %s", body)
			}
			if tc.afterOutput {
				if text != "partial" || !strings.Contains(body, `"stream_interrupted"`) || strings.Contains(body, "[DONE]") {
					t.Fatalf("committed stream failure: text=%q body=%s", text, body)
				}
			} else if body != "" {
				t.Fatalf("bytes were written before the first valid event: %s", body)
			}
		})
	}
}

func TestReviewUpstreamNullToolChoiceDoesNotRequireToolSupport(t *testing.T) {
	base := Route{Enabled: true, Available: true, ProviderStatus: "ready", ProviderAPIKey: "secret", ProviderProtocol: ProtocolOpenAI, Capabilities: Capabilities{
		Chat: CapabilitySupported, InputText: CapabilitySupported, OutputText: CapabilitySupported, Tools: CapabilityUnsupported,
	}}
	withoutTools, withTools := base, base
	withoutTools.ID = 1
	withTools.ID, withTools.Capabilities.Tools = 2, CapabilitySupported
	const declaration = `"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}],`
	for _, tc := range []struct {
		name, fields, rawChoice string
		want                    []int64
	}{
		{"no tool fields", ``, "", []int64{1, 2}},
		{"null tool_choice", `"tool_choice":null,`, "null", []int64{1, 2}},
		{"null tool_choice with empty tools", `"tool_choice":null,"tools":[],`, "null", []int64{1, 2}},
		{"explicit tool_choice", `"tool_choice":"auto",`, `"auto"`, []int64{2}},
		{"declared tools", declaration, "", []int64{2}},
		{"declared tools with null tool_choice", declaration + `"tool_choice":null,`, "null", []int64{2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := auditRequest(t, `{"model":"m",`+tc.fields+`"messages":[{"role":"user","content":"hi"}]}`)
			if string(req.ToolChoice) != tc.rawChoice {
				t.Fatalf("tool_choice was parsed as %q, want %q", req.ToolChoice, tc.rawChoice)
			}
			var got []int64
			for _, route := range filterRoutes([]Route{withoutTools, withTools}, req) {
				got = append(got, route.ID)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("eligible routes=%v, want %v", got, tc.want)
			}
		})
	}
}

func TestReviewUpstreamNullToolChoiceRoutesToRouteWithoutToolSupport(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"ok","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"tools were not needed"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":4}}`)
	}))
	t.Cleanup(up.Close)
	route := diagnosticRoute(up.URL)
	route.ID = 1
	route.Capabilities = Capabilities{Chat: CapabilitySupported, Tools: CapabilityUnsupported}

	g := testServer(t, testStore(t)).gateway
	req := auditRequest(t, `{"model":"m","tool_choice":null,"messages":[{"role":"user","content":"hi"}]}`)
	result, attempts, err := g.ExecuteNonStream(context.Background(), req, []Route{route})
	if err != nil || result.route.ID != 1 || result.text != "tools were not needed" || calls.Load() != 1 || len(attempts) != 1 {
		t.Fatalf("calls=%d result=%q route=%d attempts=%+v err=%v", calls.Load(), result.text, result.route.ID, attempts, err)
	}
}

// reviewUpstreamCancelAfterDecodeAdapter cancels the request context once a
// non-stream upstream response has been decoded: the gateway then owns a
// complete result but has not written a downstream byte yet.
type reviewUpstreamCancelAfterDecodeAdapter struct {
	Adapter
	cancel context.CancelFunc
}

func (a reviewUpstreamCancelAfterDecodeAdapter) DecodeChatResponse(route Route, in ChatRequest, body []byte) ([]byte, Usage, string, error) {
	payload, usage, text, err := a.Adapter.DecodeChatResponse(route, in, body)
	a.cancel()
	return payload, usage, text, err
}

// reviewUpstreamStreamFailureServer ends every streaming request without a
// terminal marker, which makes a multimodal request eligible for the one-shot
// non-stream fallback, and answers that fallback with a complete completion.
func reviewUpstreamStreamFailureServer(t *testing.T, nonstreamCalls *atomic.Int32) *httptest.Server {
	t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Stream bool `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&input)
		if input.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			return
		}
		nonstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"fallback-id","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"fallback answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":4,"total_tokens":14}}`)
	}))
	t.Cleanup(up.Close)
	return up
}

func TestReviewUpstreamCancelledAfterMultimodalFallbackKeepsRouteAndUsage(t *testing.T) {
	var nonstreamCalls atomic.Int32
	up := reviewUpstreamStreamFailureServer(t, &nonstreamCalls)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	g := testServer(t, testStore(t)).gateway
	g.adapters = NewAdapterRegistry(reviewUpstreamCancelAfterDecodeAdapter{Adapter: NewOpenAIAdapter(), cancel: cancel})
	// The non-stream replay is only allowed on routes without a per-token bill.
	route := nativeMultimodalRoute(up.URL)
	route.CostType = "free"

	w := httptest.NewRecorder()
	got, usage, _, _, attempts, err := g.ExecuteStream(ctx, w, nativeMultimodalRequest(t, "image"), []Route{route})
	var diagnostic *diagnosticError
	if !errors.Is(err, context.Canceled) || !errors.As(err, &diagnostic) || diagnostic.code != "downstream_closed" {
		t.Fatalf("the cancellation was not the reported outcome: %v", err)
	}
	if nonstreamCalls.Load() != 1 || len(attempts) != 2 || w.Body.Len() != 0 {
		t.Fatalf("nonstream=%d attempts=%+v body=%q", nonstreamCalls.Load(), attempts, w.Body.String())
	}
	if got == nil || got.ID != route.ID {
		t.Fatalf("the completed fallback route was dropped: %v", got)
	}
	if usage.InputTokens == nil || usage.OutputTokens == nil || *usage.InputTokens != 10 || *usage.OutputTokens != 4 {
		t.Fatalf("usage=%+v", usage)
	}
	if cost := ComputeCost(*got, usage); cost == nil || *cost != 0 {
		t.Fatalf("cost=%v", cost)
	}
	if d := requestDiagnostics(attempts); d == nil || d.RequestOutcome != "downstream_closed" || d.ErrorCode != "downstream_closed" {
		t.Fatalf("request diagnostics=%+v", d)
	}
}

func TestReviewUpstreamCancelledAfterMultimodalFallbackLogsRouteProviderAndCost(t *testing.T) {
	var nonstreamCalls atomic.Int32
	up := reviewUpstreamStreamFailureServer(t, &nonstreamCalls)
	store := testStore(t)
	key, group := seedGateway(t, store, up.URL+"/one/v1", up.URL+"/two/v1")
	routes, err := store.GroupRoutes(context.Background(), group.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range routes {
		route.Capabilities.InputText, route.Capabilities.InputImage, route.Capabilities.OutputText = CapabilitySupported, CapabilitySupported, CapabilitySupported
		_, err = store.UpdateRoute(context.Background(), route.ID, RouteInput{ProviderModelID: route.ProviderModelID, Alias: route.Alias, Enabled: true, PublicVisible: true, CostType: "free", Capabilities: route.Capabilities})
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app := testServer(t, store)
	app.gateway.adapters = NewAdapterRegistry(reviewUpstreamCancelAfterDecodeAdapter{Adapter: NewOpenAIAdapter(), cancel: cancel})

	body := `{"model":"route-1","stream":true,"messages":[{"role":"user","content":[{"type":"text","text":"describe"},{"type":"image_url","image_url":{"url":"data:image/png;base64,` + testPNGBase64 + `"}}]}]}`
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body)).WithContext(ctx)
	r.Host = "api.example.invalid"
	r.RemoteAddr = "127.0.0.1:32123"
	r.Header.Set("Authorization", "Bearer "+key.DisplayPrefix)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	app.Handler().ServeHTTP(w, r)

	var alias, provider, finalError string
	var cost, input, output sql.NullInt64
	var success int
	if err = store.DB().QueryRow(`SELECT actual_route_alias,provider_name,cost_nano,input_tokens,output_tokens,success,final_error FROM request_logs WHERE id=?`, w.Header().Get("X-Request-ID")).Scan(&alias, &provider, &cost, &input, &output, &success, &finalError); err != nil {
		t.Fatal(err)
	}
	if nonstreamCalls.Load() != 1 || success != 0 || finalError != "downstream_closed" {
		t.Fatalf("nonstream=%d success=%d final_error=%q", nonstreamCalls.Load(), success, finalError)
	}
	if alias != "route-1" || provider != "p1" || !cost.Valid || cost.Int64 != 0 || !input.Valid || input.Int64 != 10 || !output.Valid || output.Int64 != 4 {
		t.Fatalf("request log route=%q provider=%q cost=%+v input=%+v output=%+v", alias, provider, cost, input, output)
	}
}

func TestReviewUpstreamConnectTimeoutBoundsDNSLookup(t *testing.T) {
	const connect = 150 * time.Millisecond
	g := testServer(t, testStore(t)).gateway
	type observation struct {
		deadline time.Time
		bounded  bool
	}
	observed := make(chan observation, 1)
	g.lookupNetIP = func(ctx context.Context, _, _ string) ([]netip.Addr, error) {
		deadline, bounded := ctx.Deadline()
		select {
		case observed <- observation{deadline, bounded}:
		default:
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5 * time.Second):
			// Keeps an unbounded lookup from hanging the test run.
			return nil, errors.New("DNS lookup was not bounded by the connect timeout")
		}
	}
	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://slow-dns.example.test/v1/models", nil)
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	response, err := g.httpClient(connect).Do(request)
	elapsed := time.Since(started)
	if err == nil {
		response.Body.Close()
		t.Fatal("a request with a stalled DNS lookup succeeded")
	}
	if !errors.Is(err, context.DeadlineExceeded) || elapsed > 2500*time.Millisecond {
		t.Fatalf("stalled DNS was not cut off by the %s connect timeout: elapsed=%s err=%v", connect, elapsed, err)
	}
	select {
	case seen := <-observed:
		if !seen.bounded || seen.deadline.After(started.Add(connect+time.Second)) {
			t.Fatalf("the lookup context carried no connect-phase deadline: %+v", seen)
		}
	default:
		t.Fatal("the DNS lookup was never reached")
	}
}

func TestReviewUpstreamSlowDNSFallsBackAtConnectTimeout(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"ok","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"fallback-ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`)
	}))
	t.Cleanup(up.Close)
	parsed, err := url.Parse(up.URL)
	if err != nil {
		t.Fatal(err)
	}
	g := testServer(t, testStore(t)).gateway
	t.Cleanup(g.CloseUpstreams)
	g.lookupNetIP = func(ctx context.Context, _, host string) ([]netip.Addr, error) {
		if address, parseErr := netip.ParseAddr(host); parseErr == nil {
			return []netip.Addr{address}, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(8 * time.Second):
			// Keeps an unbounded lookup from hanging the test run.
			return nil, errors.New("DNS lookup was not bounded by the connect timeout")
		}
	}
	connectSeconds := 1
	slow := diagnosticRoute("http://slow-dns.example.test:" + parsed.Port())
	slow.ID, slow.ConnectTimeoutSec = 1, &connectSeconds
	fast := diagnosticRoute(up.URL)
	fast.ID = 2

	started := time.Now()
	result, attempts, err := g.ExecuteNonStream(context.Background(), auditRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}]}`), []Route{slow, fast})
	elapsed := time.Since(started)
	if err != nil || result.route.ID != 2 || len(attempts) != 2 || attempts[0].Status != "failed" || attempts[1].Status != "success" {
		t.Fatalf("result=%d attempts=%+v err=%v", result.route.ID, attempts, err)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("slow DNS delayed the fallback to the next route by %s despite a %ds connect timeout", elapsed, connectSeconds)
	}
}

func TestReviewUpstreamConnectPhaseContextLeavesEstablishedConnectionUsable(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(up.Close)
	parsed, err := url.Parse(up.URL)
	if err != nil {
		t.Fatal(err)
	}
	g := testServer(t, testStore(t)).gateway
	t.Cleanup(g.CloseUpstreams)
	var lookups atomic.Int32
	g.lookupNetIP = func(context.Context, string, string) ([]netip.Addr, error) {
		lookups.Add(1)
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	// Zero keeps net.Dialer's convention of no explicit connect timeout.
	for _, connect := range []time.Duration{time.Second, 0} {
		t.Run(connect.String(), func(t *testing.T) {
			lookups.Store(0)
			client := g.httpClient(connect)
			var reused [2]bool
			for i := range reused {
				trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { reused[i] = info.Reused }}
				request, err := http.NewRequestWithContext(httptrace.WithClientTrace(context.Background(), trace), http.MethodGet, "http://dns-fixture.example.test:"+parsed.Port()+"/", nil)
				if err != nil {
					t.Fatal(err)
				}
				response, err := client.Do(request)
				if err != nil {
					t.Fatalf("request %d failed: %v", i+1, err)
				}
				response.Body.Close()
			}
			if reused[0] || !reused[1] || lookups.Load() != 1 {
				t.Fatalf("connection was not kept alive after the dial context ended: reused=%v lookups=%d", reused, lookups.Load())
			}
		})
	}
}

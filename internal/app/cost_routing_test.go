package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// gpt-6.1-terra as published: $1 input, $0.05 cached, $1.25 cache write, $5
// output; above 272K input tokens 2x input/cache and 1.5x output.
func terraRoute() Route {
	return Route{ID: 9, CostType: "paid", InputPriceNano: new(int64(1_000_000_000)), OutputPriceNano: new(int64(5_000_000_000)), Pricing: &RoutePricing{
		CachedInputPriceNano: new(int64(50_000_000)), CacheWritePriceNano: new(int64(1_250_000_000)), LongContextThresholdTokens: new(int64(272_000)),
		LongContextInputMultiplierMilli: new(int64(2000)), LongContextOutputMultiplierMilli: new(int64(1500))}}
}

func TestComputeCostPricesCacheTiersAndLongContext(t *testing.T) {
	route := terraRoute()
	short := Usage{InputTokens: new(int64(20_000)), CachedInputTokens: new(int64(15_000)), OutputTokens: new(int64(1_000)), Quality: "real"}
	// 5000 uncached x $1 + 15000 cached x $0.05 + 1000 output x $5, in nano USD.
	if cost := ComputeCost(route, short); cost == nil || *cost != 5_000_000+750_000+5_000_000 {
		t.Fatalf("short-context cost=%v", cost)
	}
	long := Usage{InputTokens: new(int64(300_000)), CachedInputTokens: new(int64(200_000)), CacheWriteTokens: new(int64(50_000)), OutputTokens: new(int64(1_000)), Quality: "real"}
	b := computeCostBreakdown(route, long)
	if b == nil || !b.LongContext || b.UncachedInputTokens != 50_000 || b.InputCostNano != 100_000_000 || b.CachedInputCostNano != 20_000_000 ||
		b.CacheWriteCostNano != 125_000_000 || b.OutputCostNano != 7_500_000 || *ComputeCost(route, long) != 252_500_000 {
		t.Fatalf("long-context breakdown=%+v", b)
	}
	// Without extended prices every input token is billed at the input rate.
	plain := route
	plain.Pricing = nil
	if cost := ComputeCost(plain, long); cost == nil || *cost != 300_000_000+5_000_000 {
		t.Fatalf("plain cost=%v", cost)
	}
	// Reported cache counts larger than the input must not produce negative tokens.
	odd := Usage{InputTokens: new(int64(10)), CachedInputTokens: new(int64(50)), CacheWriteTokens: new(int64(50)), OutputTokens: new(int64(0)), Quality: "real"}
	if b := computeCostBreakdown(route, odd); b == nil || b.UncachedInputTokens != 0 || b.CachedInputTokens != 10 || b.CacheWriteTokens != 0 {
		t.Fatalf("clamped breakdown=%+v", b)
	}
	estimated := short
	estimated.Quality = "estimated"
	if cost := ComputeCost(route, estimated); cost != nil {
		t.Fatalf("estimated usage was priced: %d", *cost)
	}
	if cost := ComputeCost(Route{CostType: "free"}, estimated); cost == nil || *cost != 0 {
		t.Fatalf("free route cost=%v", cost)
	}
}

func TestRoutePricingValidationAndStorage(t *testing.T) {
	if err := validateRoutePricing(&RoutePricing{LongContextInputMultiplierMilli: new(int64(2000))}); err == nil {
		t.Fatal("a multiplier without a threshold was accepted")
	}
	if err := validateRoutePricing(&RoutePricing{CachedInputPriceNano: new(int64(-1))}); err == nil {
		t.Fatal("a negative price was accepted")
	}
	store := testStore(t)
	ctx := context.Background()
	p, err := store.CreateProvider(ctx, ProviderInput{Name: "p", Protocol: "openai", BaseURL: "https://example.com/v1", APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.AddManualModel(ctx, p.ID, "m")
	if err != nil {
		t.Fatal(err)
	}
	pricing := terraRoute().Pricing
	in := RouteInput{ProviderModelID: m.ID, Alias: "priced", Enabled: true, CostType: "paid", InputPriceNano: new(int64(1)), OutputPriceNano: new(int64(2)), Pricing: pricing}
	route, err := store.CreateRoute(ctx, in)
	if err != nil || route.Pricing == nil || *route.Pricing.CachedInputPriceNano != 50_000_000 || *route.Pricing.LongContextThresholdTokens != 272_000 {
		t.Fatalf("created route pricing=%+v err=%v", route.Pricing, err)
	}
	in.Pricing = nil // omitted on update: keep
	if route, err = store.UpdateRoute(ctx, route.ID, in); err != nil || route.Pricing == nil {
		t.Fatalf("update without pricing dropped it: %+v err=%v", route.Pricing, err)
	}
	in.Pricing = &RoutePricing{} // empty: clear
	if route, err = store.UpdateRoute(ctx, route.ID, in); err != nil || route.Pricing != nil {
		t.Fatalf("empty pricing did not clear: %+v err=%v", route.Pricing, err)
	}
}

func TestParseOpenAITextPricingReadsCacheAndLongContextRates(t *testing.T) {
	page := "## Pricing\n\n### Text tokens\n\n| Metric | Price | Unit |\n| --- | ---: | --- |\n| Input | $1 | 1M tokens |\n| Cached input | $0.05 | 1M tokens |\n| Cache writes | $1.25 | 1M tokens |\n| Output | $5 | 1M tokens |\n\n" +
		"- Prompts with more than 272K input tokens are priced at 2x input and cache rates and 1.5x output for the full request.\n\n## Endpoints\n"
	got := parseOpenAITextPricing(page)
	if got == nil || got.InputPriceNano == nil || *got.InputPriceNano != 1_000_000_000 || got.OutputPriceNano == nil || *got.OutputPriceNano != 5_000_000_000 || got.CachedInputPriceNano == nil || *got.CachedInputPriceNano != 50_000_000 ||
		got.CacheWritePriceNano == nil || *got.CacheWritePriceNano != 1_250_000_000 || got.LongContextThresholdTokens == nil || *got.LongContextThresholdTokens != 272_000 ||
		*got.LongContextInputMultiplierMilli != 2000 || *got.LongContextOutputMultiplierMilli != 1500 {
		t.Fatalf("parsed pricing=%+v", got)
	}
	// Optional rows that cannot be read leave those rates unset instead of
	// rejecting the standard input/output pair.
	partial := strings.Replace(page, "| Cached input | $0.05 |", "| Cached input | - |", 1)
	if got := parseOpenAITextPricing(partial); got == nil || got.CachedInputPriceNano != nil || got.InputPriceNano == nil || *got.InputPriceNano != 1_000_000_000 {
		t.Fatalf("partial pricing=%+v", got)
	}
}

func TestOpenAIUsageReadsCacheDetails(t *testing.T) {
	chat := parseOpenAIUsage(json.RawMessage(`{"prompt_tokens":23,"completion_tokens":4,"prompt_tokens_details":{"cached_tokens":16,"cache_write_tokens":2}}`))
	if chat.Quality != "real" || *chat.CachedInputTokens != 16 || *chat.CacheWriteTokens != 2 || len(chat.Raw) == 0 {
		t.Fatalf("chat usage=%+v", chat)
	}
	var root map[string]json.RawMessage
	_ = json.Unmarshal([]byte(`{"service_tier":"default","usage":{"input_tokens":30,"output_tokens":5,"input_tokens_details":{"cached_tokens":24}}}`), &root)
	native := nativeResponsesUsage(root)
	if native.Quality != "real" || *native.CachedInputTokens != 24 || native.CacheWriteTokens != nil || native.ServiceTier != "default" {
		t.Fatalf("native usage=%+v", native)
	}
}

func TestOfficialOpenAIStreamAlwaysCarriesUsage(t *testing.T) {
	route := diagnosticRoute("https://api.openai.com/v1")
	req := auditRequest(t, `{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	upstream, changes, err := NewOpenAIAdapter().BuildChatRequest(context.Background(), route, req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(upstream.Body)
	if !strings.Contains(string(body), `"stream_options":{"include_usage":true}`) || !strings.Contains(strings.Join(changes, ","), "include_usage") {
		t.Fatalf("usage not requested upstream: %s changes=%v", body, changes)
	}
	// The client did not ask for usage, so the usage-only chunk is consumed by
	// the gateway and the content chunk carries no usage member.
	sse := "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":9,\"completion_tokens\":1,\"prompt_tokens_details\":{\"cached_tokens\":8}}}\n\ndata: [DONE]\n\n"
	decoder := NewOpenAIAdapter().NewStreamDecoder(route, req, strings.NewReader(sse))
	data, _, usage, valid, done, err := decoder.Next()
	if err != nil || !valid || done || usage != nil || strings.Contains(string(data), "usage") {
		t.Fatalf("content chunk data=%s usage=%v err=%v", data, usage, err)
	}
	data, _, usage, valid, _, err = decoder.Next()
	if err != nil || !valid || data != nil || usage == nil || *usage.InputTokens != 9 || *usage.CachedInputTokens != 8 {
		t.Fatalf("usage chunk data=%s usage=%+v err=%v", data, usage, err)
	}
	if _, _, _, _, done, err = decoder.Next(); !done || err != nil {
		t.Fatalf("terminal done=%v err=%v", done, err)
	}
	// A client that asked for usage keeps receiving it unchanged.
	asked := auditRequest(t, `{"model":"m","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}]}`)
	decoder = NewOpenAIAdapter().NewStreamDecoder(route, asked, strings.NewReader(sse))
	_, _, _, _, _, _ = decoder.Next()
	if data, _, _, _, _, _ = decoder.Next(); !strings.Contains(string(data), `"usage"`) {
		t.Fatalf("requested usage chunk was hidden: %s", data)
	}
}

// statusSequence answers each call with the next status (200 = a valid completion).
func statusSequence(t *testing.T, retryAfter string, statuses ...int) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(calls.Add(1)) - 1
		status := http.StatusOK
		if i < len(statuses) {
			status = statuses[i]
		}
		w.Header().Set("Content-Type", "application/json")
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.WriteHeader(status)
		if status == http.StatusOK {
			_, _ = io.WriteString(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1}}`)
		} else {
			_, _ = io.WriteString(w, `{"error":{"message":"no"}}`)
		}
	}))
	t.Cleanup(up.Close)
	return up, &calls
}

func TestRateLimitedRouteCoolsDownAndIsSkipped(t *testing.T) {
	g := testServer(t, testStore(t)).gateway
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	g.cooldowns.clock = func() time.Time { return now }
	limited, limitedCalls := statusSequence(t, "30", http.StatusTooManyRequests, http.StatusTooManyRequests, http.StatusTooManyRequests)
	healthy, healthyCalls := statusSequence(t, "")
	first, second := diagnosticRoute(limited.URL), diagnosticRoute(healthy.URL)
	first.ID, second.ID = 1, 2
	req := auditRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}]}`)

	if result, _, err := g.ExecuteNonStream(context.Background(), req, []Route{first, second}); err != nil || result.route.ID != 2 {
		t.Fatalf("first request route=%d err=%v", result.route.ID, err)
	}
	// Within Retry-After the limited route is not called again.
	if result, attempts, err := g.ExecuteNonStream(context.Background(), req, []Route{first, second}); err != nil || result.route.ID != 2 || len(attempts) != 1 || limitedCalls.Load() != 1 {
		t.Fatalf("second request route=%d attempts=%d limited calls=%d err=%v", result.route.ID, len(attempts), limitedCalls.Load(), err)
	}
	// With only the cooling route left the caller is answered at once.
	_, attempts, err := g.ExecuteNonStream(context.Background(), req, []Route{first})
	var api *APIError
	if !errors.As(err, &api) || api.Status != http.StatusTooManyRequests || api.Code != "upstream_cooldown" || api.RetryAfter != "31" || len(attempts) != 0 || limitedCalls.Load() != 1 {
		t.Fatalf("cooling-only request err=%+v attempts=%d calls=%d", err, len(attempts), limitedCalls.Load())
	}
	// The playground deliberately probes a cooling route.
	if _, _, err := g.ExecuteNonStream(withPlaygroundRun(context.Background()), req, []Route{first}); err == nil || limitedCalls.Load() != 2 {
		t.Fatalf("playground probe calls=%d err=%v", limitedCalls.Load(), err)
	}
	// After the wait the route is tried again.
	now = now.Add(31 * time.Second)
	if _, _, err := g.ExecuteNonStream(context.Background(), req, []Route{first}); err == nil || limitedCalls.Load() != 3 || healthyCalls.Load() != 2 {
		t.Fatalf("after cooldown limited=%d healthy=%d err=%v", limitedCalls.Load(), healthyCalls.Load(), err)
	}
}

func TestRepeatedServerErrorsCoolRouteDown(t *testing.T) {
	var c routeCooldowns
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	c.clock = func() time.Time { return now }
	for range cooldownErrorThreshold - 1 {
		c.failure(7, http.StatusBadGateway, "")
	}
	if _, cooling := c.active(7); cooling {
		t.Fatal("cooling before the error threshold")
	}
	c.failure(7, 0, "")
	if state, cooling := c.active(7); !cooling || state.Reason != cooldownReasonErrors {
		t.Fatalf("state=%+v cooling=%v", state, cooling)
	}
	c.success(7)
	c.failure(7, http.StatusNotFound, "")
	if _, cooling := c.active(7); cooling {
		t.Fatal("a 404 or a recovered route must not cool down")
	}
}

func TestRejectedRequestIsNotReplayedOnOtherRoutes(t *testing.T) {
	g := testServer(t, testStore(t)).gateway
	rejecting, rejectingCalls := statusSequence(t, "", http.StatusBadRequest)
	other, otherCalls := statusSequence(t, "")
	first, second := diagnosticRoute(rejecting.URL), diagnosticRoute(other.URL)
	first.ID, second.ID = 1, 2
	req := auditRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}]}`)
	_, attempts, err := g.ExecuteNonStream(context.Background(), req, []Route{first, second})
	var api *APIError
	if !errors.As(err, &api) || api.Status != http.StatusBadRequest || rejectingCalls.Load() != 1 || otherCalls.Load() != 0 || len(attempts) != 1 {
		t.Fatalf("err=%+v calls=%d/%d attempts=%d", err, rejectingCalls.Load(), otherCalls.Load(), len(attempts))
	}
	if _, cooling := g.cooldowns.active(1); cooling {
		t.Fatal("a rejected request cooled the route down")
	}
}

func TestFailedRequestIsAttributedToLastCalledRoute(t *testing.T) {
	store := testStore(t)
	up, _ := statusSequence(t, "", http.StatusBadGateway, http.StatusBadGateway)
	key, _ := seedGateway(t, store, up.URL+"/one/v1", up.URL+"/two/v1")
	app := testServer(t, store)
	w := request(app.Handler(), http.MethodPost, "/v1/chat/completions", "api.example.invalid", key.DisplayPrefix, []byte(`{"model":"general-chat","messages":[{"role":"user","content":"hi"}]}`))
	var alias, provider string
	if err := store.DB().QueryRow(`SELECT actual_route_alias,provider_name FROM request_logs WHERE id=?`, w.Header().Get("X-Request-ID")).Scan(&alias, &provider); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusBadGateway || alias != "route-2" || provider != "p2" {
		t.Fatalf("status=%d route=%q provider=%q", w.Code, alias, provider)
	}
	routes := usageView(t, store, nil)["rows"].([]map[string]any)
	if len(routes) != 1 || routes[0]["group"] != "route-2" || routes[0]["failures"] != int64(1) {
		t.Fatalf("route stats=%v", routes)
	}
}

func TestPlaygroundResponsesRunsNativeRequestAndReportsCost(t *testing.T) {
	var sent map[string]any
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			t.Errorf("path=%s", r.URL.Path)
		}
		_ = json.NewDecoder(r.Body).Decode(&sent)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"resp_1","object":"response","status":"completed","service_tier":"default","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}],"usage":{"input_tokens":2000000,"output_tokens":1000,"input_tokens_details":{"cached_tokens":1000000}}}`)
	}))
	t.Cleanup(up.Close)
	store := testStore(t)
	ctx := context.Background()
	p, err := store.CreateProvider(ctx, ProviderInput{Name: "openai", Protocol: "openai", BaseURL: up.URL + "/v1", APIKey: "provider-secret"})
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.AddManualModel(ctx, p.ID, "gpt-test")
	if err != nil {
		t.Fatal(err)
	}
	route, err := store.CreateRoute(ctx, RouteInput{ProviderModelID: m.ID, Alias: "gpt-alias", Enabled: true, PublicVisible: true, CostType: "paid",
		InputPriceNano: new(int64(1_000_000_000)), OutputPriceNano: new(int64(5_000_000_000)), Pricing: &RoutePricing{CachedInputPriceNano: new(int64(50_000_000))}})
	if err != nil {
		t.Fatal(err)
	}
	limited, err := store.CreateKey(ctx, KeyInput{Name: "limited", Enabled: boolp(true), PermissionMode: "selected", AllowedModels: []string{"other"}}, "sk-gw-limited-secret-123456789012")
	if err != nil {
		t.Fatal(err)
	}
	app := testServer(t, store)
	run := func(input playgroundInput) (int, map[string]any) {
		body, _ := json.Marshal(input)
		w := httptest.NewRecorder()
		app.adminPlayground(w, httptest.NewRequest(http.MethodPost, "/admin/api/tools/playground", strings.NewReader(string(body))))
		var result map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &result)
		return w.Code, result
	}
	request := json.RawMessage(`{"model":"gpt-alias","input":"hi","store":false,"max_output_tokens":50}`)
	code, result := run(playgroundInput{API: "responses", TargetType: "route", TargetID: route.ID, Request: request})
	if code != http.StatusOK || result["success"] != true || result["api"] != "responses" || result["text"] != "hello" || result["actual_route"] != "gpt-alias" {
		t.Fatalf("code=%d result=%v", code, result)
	}
	if sent["model"] != "gpt-test" || sent["input"] != "hi" || sent["store"] != false {
		t.Fatalf("upstream body=%v", sent)
	}
	var endpoint string
	if err := store.DB().QueryRow(`SELECT endpoint FROM request_telemetry WHERE request_id=?`, result["request_id"]).Scan(&endpoint); err != nil || endpoint != "/v1/responses" {
		t.Fatalf("telemetry endpoint=%q err=%v", endpoint, err)
	}
	// 1M uncached x $1 + 1M cached x $0.05 + 1000 output x $5.
	if result["cost_nano"] != float64(1_000_000_000+50_000_000+5_000_000) || result["cost_breakdown"] == nil || result["usage_raw"] == nil {
		t.Fatalf("cost=%v breakdown=%v usage_raw=%v", result["cost_nano"], result["cost_breakdown"], result["usage_raw"])
	}
	upstreams, _ := result["upstream_requests"].([]any)
	if len(upstreams) != 1 || strings.Contains(string(mustJSON(t, upstreams)), "provider-secret") || !strings.Contains(string(mustJSON(t, upstreams)), `"max_output_tokens":50`) {
		t.Fatalf("upstream requests=%v", upstreams)
	}
	var cost, cached int64
	if err := store.DB().QueryRow(`SELECT cost_nano,cached_input_tokens FROM request_logs WHERE id=?`, result["request_id"]).Scan(&cost, &cached); err != nil || cost != 1_055_000_000 || cached != 1_000_000 {
		t.Fatalf("log cost=%d cached=%d err=%v", cost, cached, err)
	}
	var owners int
	if err := store.DB().QueryRow(`SELECT count(*) FROM native_response_owners`).Scan(&owners); err != nil || owners != 0 {
		t.Fatalf("playground registered %d native objects err=%v", owners, err)
	}
	// Running as a key applies that key's allow-list.
	if code, _ := run(playgroundInput{API: "responses", TargetType: "route", TargetID: route.ID, KeyID: &limited.ID, Request: request}); code != http.StatusForbidden {
		t.Fatalf("run-as-key status=%d", code)
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

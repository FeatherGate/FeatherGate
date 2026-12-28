package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/url"
	"testing"
	"time"
)

// usageView runs the default 使用统计 query (last 30 days, grouped by route), optionally adjusted.
func usageView(t *testing.T, s *Store, adjust func(*UsageQuery)) map[string]any {
	t.Helper()
	q, err := ParseUsageQuery(url.Values{}, time.Now(), s.shanghai)
	if err != nil {
		t.Fatal(err)
	}
	if adjust != nil {
		adjust(&q)
	}
	view, err := s.UsageAnalytics(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	return view
}

type usageFixtureRow struct {
	id, key, model, source string
	route                  *Route
	started                time.Time
	success                bool
	input, cached, output  int64
	cost                   any
	duration               int64
}

func insertUsageRow(t *testing.T, s *Store, r usageFixtureRow) {
	t.Helper()
	var routeID, alias, provider any = nil, "", ""
	if r.route != nil {
		routeID, alias, provider = r.route.ID, r.route.Alias, r.route.ProviderName
	}
	finalError := ""
	if !r.success {
		finalError = "all_routes_failed"
	}
	_, err := s.DB().Exec(`INSERT INTO request_logs(id,downstream_key_name,client_model,actual_route_id,actual_route_alias,provider_name,source,success,http_status,
started_at,duration_ms,input_tokens,cached_input_tokens,output_tokens,usage_quality,cost_nano,final_error) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,'real',?,?)`,
		r.id, r.key, r.model, routeID, alias, provider, r.source, boolInt(r.success), 200, r.started.UnixMilli(), r.duration,
		r.input, r.cached, r.output, r.cost, finalError)
	if err != nil {
		t.Fatal(err)
	}
}

func TestUsageAnalyticsFiltersGroupsComparesAndPricesCache(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	_, group := seedGateway(t, store, "https://one.invalid/v1", "https://two.invalid/v1")
	routes, err := store.GroupRoutes(ctx, group.ID)
	if err != nil {
		t.Fatal(err)
	}
	paid, free := routes[0], routes[1]
	// $1 input, $0.10 cached input, $5 output per 1M tokens.
	input, output, cachedPrice := int64(1_000_000_000), int64(5_000_000_000), int64(100_000_000)
	if _, err := store.UpdateRoute(ctx, paid.ID, RouteInput{ProviderModelID: paid.ProviderModelID, Alias: paid.Alias, Enabled: true, PublicVisible: true,
		CostType: "paid", InputPriceNano: &input, OutputPriceNano: &output, Pricing: &RoutePricing{CachedInputPriceNano: &cachedPrice}, Capabilities: paid.Capabilities}); err != nil {
		t.Fatal(err)
	}
	if paid, err = store.Route(ctx, paid.ID); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	day := 24 * time.Hour
	rows := []usageFixtureRow{
		// 1M input of which 600k cached, 1k output: billed $0.4 + $0.06 + $0.005 = $0.465.
		{id: "paid-a", key: "alice", model: "m1", source: "api", route: &paid, started: now.Add(-time.Hour), success: true, input: 1_000_000, cached: 600_000, output: 1000, cost: int64(465_000_000), duration: 100},
		{id: "paid-b", key: "alice", model: "m1", source: "api", route: &paid, started: now.Add(-2 * time.Hour), success: true, input: 1000, output: 10, cost: int64(1_050_000), duration: 300},
		{id: "free-a", key: "bob", model: "m2", source: "api", route: &free, started: now.Add(-3 * time.Hour), success: true, input: 50, output: 5, cost: int64(0), duration: 200},
		{id: "fail-a", key: "carol", model: "m2", source: "playground", route: &free, started: now.Add(-4 * time.Hour), duration: 50},
		// Previous 30-day period.
		{id: "old-a", key: "alice", model: "m1", source: "api", route: &paid, started: now.Add(-40 * day), success: true, input: 100, output: 1, cost: int64(105_000), duration: 10},
	}
	for _, row := range rows {
		insertUsageRow(t, store, row)
	}
	if err := store.reservePlaygroundRequest(ctx, "m2", "still-running", now.Add(-time.Minute), nil); err != nil {
		t.Fatal(err)
	}

	view := usageView(t, store, nil)
	totals := view["totals"].(map[string]any)
	if totals["requests"] != int64(5) || totals["running"] != int64(1) || totals["failures"] != int64(1) || totals["success_rate"] != float64(3)/4 {
		t.Fatalf("totals: %#v", totals)
	}
	if totals["cost_nano"] != int64(466_050_000) || totals["paid_requests"] != int64(2) {
		t.Fatalf("cost: %#v", totals)
	}
	// Savings: the 600k cached tokens at $1 instead of $0.10.
	if totals["savings_nano"] != int64(540_000_000) {
		t.Fatalf("savings: %#v", totals["savings_nano"])
	}
	breakdown := totals["cost_breakdown"].(map[string]any)
	if breakdown["cached_input_cost_nano"] != int64(60_000_000) || breakdown["uncached_input_tokens"] != int64(401_000) || breakdown["requests"] != int64(2) {
		t.Fatalf("breakdown: %#v", breakdown)
	}
	previous := view["previous"].(map[string]any)
	if previous["requests"] != int64(1) || previous["cost_nano"] != int64(105_000) {
		t.Fatalf("previous: %#v", previous)
	}
	byRoute := map[any]map[string]any{}
	for _, row := range view["rows"].([]map[string]any) {
		byRoute[row["group"]] = row
	}
	if byRoute[paid.Alias]["requests"] != int64(2) || byRoute[paid.Alias]["previous"].(map[string]any)["requests"] != int64(1) || byRoute[free.Alias]["failures"] != int64(1) {
		t.Fatalf("route rows: %#v", byRoute)
	}
	if view["routes"].(map[string]usageRouteInfo)[paid.Alias].CachedInputPriceNano == nil {
		t.Fatal("route prices missing")
	}

	// Filters combine; the options still list every value seen in the range.
	filtered := usageView(t, store, func(q *UsageQuery) {
		q.Filters = map[string]string{"source": "api", "cost_type": "free"}
		q.Group, q.Group2 = "key", "model"
	})
	rowsOut := filtered["rows"].([]map[string]any)
	if len(rowsOut) != 1 || rowsOut[0]["group"] != "bob" || rowsOut[0]["group2"] != "m2" {
		t.Fatalf("filtered rows: %#v", rowsOut)
	}
	// alice, bob, carol, and the reserved Playground run.
	if keys := filtered["options"].(map[string][]usageOption)["key"]; len(keys) != 4 || keys[0].Value != "alice" {
		t.Fatalf("key options: %#v", keys)
	}

	// Split series: top 1 key by cost, the rest folded into "other".
	split := usageView(t, store, func(q *UsageQuery) { q.Split, q.Metric, q.Top = "key", "cost", 1 })
	groups := split["series"].(map[string]any)["groups"].([]map[string]any)
	if len(groups) != 2 || groups[0]["value"] != "alice" || groups[1]["value"] != usageOtherValue {
		t.Fatalf("split groups: %#v", groups)
	}
	if split["range"].(map[string]any)["bucket"] != "day" {
		t.Fatalf("auto bucket: %#v", split["range"])
	}
}

func TestUsageAnalyticsRangeValidation(t *testing.T) {
	store := testStore(t)
	now := time.Now()
	insertUsageRow(t, store, usageFixtureRow{id: "ancient", key: "k", model: "m", source: "api", started: now.Add(-200 * 24 * time.Hour), success: true})
	for _, bad := range []url.Values{
		{"group": {"nope"}},
		{"group": {"key"}, "group2": {"key"}},
		{"metric": {"bogus"}},
		{"from": {now.Format(time.RFC3339)}, "to": {now.Add(-time.Hour).Format(time.RFC3339)}},
		{"bucket": {"minute"}},
	} {
		if _, err := ParseUsageQuery(bad, now, store.shanghai); err == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
	// "All time" starts at the day of the first request; hourly buckets over it are refused.
	q, err := ParseUsageQuery(url.Values{"from": {"2000-01-01T00:00:00Z"}, "bucket": {"hour"}}, now, store.shanghai)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UsageAnalytics(context.Background(), q); err == nil {
		t.Fatal("4800 hourly buckets accepted")
	}
	q.Bucket = "auto"
	view, err := store.UsageAnalytics(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	r := view["range"].(map[string]any)
	if from := r["from"].(time.Time); now.Sub(from) > 201*24*time.Hour || r["bucket"] != "week" {
		t.Fatalf("all-time range: %#v", r)
	}
}

func TestUsageQueryEffortFailureKindAndP99(t *testing.T) {
	now := time.Now()
	for _, metric := range []string{"ttft_p99", "duration_p99"} {
		for _, dims := range [][3]string{{"route", "effort", "failure_kind"}, {"failure_kind", "route", "effort"}, {"effort", "failure_kind", "route"}} {
			q, err := ParseUsageQuery(url.Values{
				"group": {dims[0]}, "group2": {dims[1]}, "split": {dims[2]}, "metric": {metric},
				"effort": {"xhigh"}, "failure_kind": {"timeout_max_duration"},
			}, now, time.UTC)
			if err != nil || q.Group != dims[0] || q.Group2 != dims[1] || q.Split != dims[2] || q.Metric != metric ||
				q.Filters["effort"] != "xhigh" || q.Filters["failure_kind"] != "timeout_max_duration" {
				t.Fatalf("query=%#v err=%v", q, err)
			}
		}
	}
	for _, bad := range []url.Values{
		{"group": {"effort"}, "group2": {"effort"}},
		{"group": {"failure_kind"}, "group2": {"failure_kind"}},
		{"split": {"unknown_failure_kind"}},
	} {
		if _, err := ParseUsageQuery(bad, now, time.UTC); err == nil {
			t.Fatalf("accepted invalid dimensions: %v", bad)
		}
	}
}

func TestUsageFailureKindUsesFinalCauseAndLastDispatchedAttempt(t *testing.T) {
	for _, test := range []struct {
		name, outcome, finalError, attempts, want string
	}{
		{"success after timeout", "success", "", `[{"diagnostics":{"error_code":"upstream_failover_timeout"}}]`, "none"},
		{"running", requestStateRunning, "", "", "none"},
		{"interrupted", requestStateInterrupted, "", "[]", "other"},
		{"final failover", "failure", "upstream_failover_timeout", "[]", "timeout_failover"},
		{"final max duration", "failure", "upstream_max_duration_timeout", "[]", "timeout_max_duration"},
		{"final idle", "failure", "upstream_idle_timeout", "[]", "timeout_idle"},
		{"final connect", "failure", "upstream_connect_timeout", "[]", "timeout_connect"},
		{"final cancellation", "failure", "downstream_closed", `[{"diagnostics":{"error_code":"upstream_failover_timeout"}}]`, "client_cancelled"},
		{"deadline cancellation", "failure", "downstream_deadline", "[]", "client_cancelled"},
		{"last dispatched timeout", "failure", "all_routes_failed", `[{"diagnostics":{"error_code":"upstream_http_error"}},{"reasoning":{"dispatch_state":"dispatch_attempted"},"diagnostics":{"error_code":"upstream_idle_timeout"}},{"reasoning":{"dispatch_state":"not_sent"},"diagnostics":{"error_code":"request_build_failed","error_stage":"prepare"}}]`, "timeout_idle"},
		{"last dispatched non-timeout", "failure", "all_routes_failed", `[{"diagnostics":{"error_code":"upstream_failover_timeout"}},{"diagnostics":{"error_code":"upstream_http_error"}}]`, "other"},
		{"unclassified last attempt", "failure", "all_routes_failed", `[{"diagnostics":{"error_code":"upstream_failover_timeout"}},{"status":"failed"}]`, "other"},
		{"skipped candidate", "failure", "all_routes_failed", `[{"diagnostics":{"error_code":"upstream_max_duration_timeout"}},{"status":"skipped"}]`, "timeout_max_duration"},
		{"connect stage", "failure", "all_routes_failed", `[{"diagnostics":{"error_code":"upstream_timeout","error_stage":"connect"}}]`, "timeout_connect"},
		{"generic timeout without stage", "failure", "upstream_timeout", "[]", "other"},
		{"request cancelled between attempts", "failure", "all_routes_failed", `[{"diagnostics":{"error_code":"upstream_http_error","request_error":{"code":"downstream_closed","stage":"headers","source":"downstream"}}}]`, "client_cancelled"},
		{"request limit between attempts", "failure", "all_routes_failed", `[{"diagnostics":{"error_code":"upstream_http_error","request_error":{"code":"upstream_max_duration_timeout","stage":"max_duration","source":"gateway"}}}]`, "timeout_max_duration"},
		{"historical header limit", "failure", "all_routes_failed", `[{"diagnostics":{"error_code":"upstream_header_timeout"}}]`, "timeout_failover"},
		{"historical total limit", "failure", "upstream_total_timeout", "[]", "timeout_max_duration"},
		{"malformed historical attempts", "failure", "all_routes_failed", "{broken", "other"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := usageFailureKind(test.outcome, test.finalError, test.attempts); got != test.want {
				t.Fatalf("failure_kind=%q want=%q", got, test.want)
			}
		})
	}
}

func TestUsageAnalyticsEffortFailureKindPreserveOutcome(t *testing.T) {
	store := testStore(t)
	now := time.Now()
	for _, row := range []struct {
		id, effort, finalError, attempts string
		success                          bool
	}{
		{"success", "xhigh", "", `[{"diagnostics":{"error_code":"upstream_failover_timeout"}}]`, true},
		{"max", "xhigh", "all_routes_failed", `[{"diagnostics":{"error_code":"upstream_max_duration_timeout"}}]`, false},
		{"idle", "high", "all_routes_failed", `[{"diagnostics":{"error_code":"upstream_idle_timeout"}}]`, false},
		{"cancelled", "", "downstream_closed", "[]", false},
	} {
		insertUsageRow(t, store, usageFixtureRow{id: row.id, key: "k", model: "m", source: "api", started: now.Add(-time.Minute), success: row.success, duration: 100})
		audit, err := json.Marshal(map[string]string{"effective_effort": row.effort})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().Exec(`UPDATE request_logs SET reasoning_json=?,attempts_json=?,final_error=?,ttft_ms=? WHERE id=?`, string(audit), row.attempts, row.finalError, 50, row.id); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.reservePlaygroundRequest(context.Background(), "m", "running-effort", now.Add(-time.Minute), nil); err != nil {
		t.Fatal(err)
	}
	view := usageView(t, store, func(q *UsageQuery) { q.Group, q.Group2, q.Split = "failure_kind", "effort", "failure_kind" })
	totals := view["totals"].(map[string]any)
	if totals["requests"] != int64(5) || totals["successes"] != int64(1) || totals["failures"] != int64(3) || totals["running"] != int64(1) || totals["success_rate"] != 0.25 {
		t.Fatalf("outcome counters changed: %#v", totals)
	}
	if totals["duration_p99_ms"] != int64(100) || totals["ttft_p99_ms"] != int64(50) {
		t.Fatalf("p99 missing: %#v", totals)
	}
	options := view["options"].(map[string][]usageOption)
	if len(options["failure_kind"]) != 4 || len(options["effort"]) != 3 {
		t.Fatalf("new dimension options: %#v", options)
	}
	if groups := view["series"].(map[string]any)["groups"].([]map[string]any); len(groups) != 4 {
		t.Fatalf("failure_kind series: %#v", groups)
	}
	filtered := usageView(t, store, func(q *UsageQuery) {
		q.Group, q.Group2, q.Split, q.Metric = "route", "effort", "effort", "ttft_p99"
		q.Filters = map[string]string{"effort": "xhigh", "failure_kind": "timeout_max_duration"}
	})
	rows := filtered["rows"].([]map[string]any)
	if len(rows) != 1 || rows[0]["group"] != usageNoneValue || rows[0]["group2"] != "xhigh" || rows[0]["failures"] != int64(1) || rows[0]["ttft_p99_ms"] != int64(50) {
		t.Fatalf("route x effort filtered rows: %#v", rows)
	}
	groups := filtered["series"].(map[string]any)["groups"].([]map[string]any)
	if len(groups) != 1 || groups[0]["value"] != "xhigh" {
		t.Fatalf("effort split series: %#v", groups)
	}
}

func TestUsageAnalyticsP99NearestRankObservedSamples(t *testing.T) {
	var agg usageAgg
	for i := int64(100); i >= 1; i-- {
		r := usageRow{finished: true, duration: i, ttft: sql.NullInt64{Int64: i * 10, Valid: true}}
		r.dims[dimOutcome] = "success"
		agg.add(&r)
	}
	running := usageRow{duration: 100000}
	running.dims[dimOutcome] = requestStateRunning
	agg.add(&running)
	out := agg.json()
	for metric, want := range map[string]int64{"duration_p95_ms": 95, "duration_p99_ms": 99, "ttft_p95_ms": 950, "ttft_p99_ms": 990} {
		if out[metric] != want {
			t.Fatalf("%s=%v want=%d", metric, out[metric], want)
		}
	}
	if out["ttft_samples"] != 100 {
		t.Fatalf("missing sample included: %#v", out)
	}
	empty := (&usageAgg{}).json()
	if empty["duration_p99_ms"] != nil || empty["ttft_p99_ms"] != nil {
		t.Fatalf("empty percentile must be null: %#v", empty)
	}
}

func TestUsageEffortHistoricalAndMalformedMetadata(t *testing.T) {
	for raw, want := range map[string]string{
		"": "unspecified", "null": "unspecified", "{}": "unspecified", "{broken": "unspecified",
		`{"effective_effort":""}`: "unspecified", `{"effective_effort":"xhigh"}`: "xhigh",
	} {
		if got := usageEffort(raw); got != want {
			t.Fatalf("effort(%q)=%q want=%q", raw, got, want)
		}
	}
}

func TestUsageAnalyticsAudioDurationAndAudioTokenBreakdowns(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	_, group := seedGateway(t, store, "https://one.invalid/v1", "https://two.invalid/v1")
	routes, err := store.GroupRoutes(ctx, group.ID)
	if err != nil {
		t.Fatal(err)
	}
	durRoute, tokRoute := routes[0], routes[1]
	minutePrice := int64(4_500_000) // $0.0045/min
	if _, err := store.UpdateRoute(ctx, durRoute.ID, RouteInput{
		ProviderModelID: durRoute.ProviderModelID, Alias: durRoute.Alias, Enabled: true, PublicVisible: true,
		CostType: "paid", Pricing: &RoutePricing{AudioMinutePriceNano: &minutePrice}, Capabilities: durRoute.Capabilities,
	}); err != nil {
		t.Fatal(err)
	}
	// Audio input $6/1M, text input $2.50/1M, cached $1/1M, output $10/1M.
	inPrice, outPrice, cachedPrice, audioInPrice := int64(2_500_000_000), int64(10_000_000_000), int64(1_000_000_000), int64(6_000_000_000)
	if _, err := store.UpdateRoute(ctx, tokRoute.ID, RouteInput{
		ProviderModelID: tokRoute.ProviderModelID, Alias: tokRoute.Alias, Enabled: true, PublicVisible: true,
		CostType: "paid", InputPriceNano: &inPrice, OutputPriceNano: &outPrice,
		Pricing:      &RoutePricing{CachedInputPriceNano: &cachedPrice, AudioInputPriceNano: &audioInPrice},
		Capabilities: tokRoute.Capabilities,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	// Duration-billed row: 9s -> 9000ms -> 675_000 nano USD, input/output tokens NULL.
	if _, err := store.DB().Exec(`INSERT INTO request_logs(id,downstream_key_name,client_model,actual_route_id,actual_route_alias,provider_name,source,success,http_status,
started_at,duration_ms,audio_duration_ms,usage_quality,cost_nano,final_error) VALUES('dur-1','alice','gpt-transcribe',?,?,?,'api',1,200,?,500,9000,'real',675000,'')`,
		durRoute.ID, durRoute.Alias, durRoute.ProviderName, now.Add(-time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	// Token-billed audio row: 1000 input (200 cached, 500 audio, 300 uncached text), 100 output.
	// Nano USD: uncached 300 * 2500 = 750_000; cached 200 * 1000 = 200_000; audio 500 * 6000 = 3_000_000;
	// output 100 * 10_000 = 1_000_000 -> total 4_950_000. Savings (cache only): 200 * (2500 - 1000) = 300_000.
	if _, err := store.DB().Exec(`INSERT INTO request_logs(id,downstream_key_name,client_model,actual_route_id,actual_route_alias,provider_name,source,success,http_status,
started_at,duration_ms,input_tokens,cached_input_tokens,audio_input_tokens,output_tokens,usage_quality,cost_nano,final_error) VALUES('tok-1','alice','gpt-4o-transcribe',?,?,?,'api',1,200,?,400,1000,200,500,100,'real',4950000,'')`,
		tokRoute.ID, tokRoute.Alias, tokRoute.ProviderName, now.Add(-30*time.Minute).UnixMilli()); err != nil {
		t.Fatal(err)
	}

	view := usageView(t, store, nil)
	totals := view["totals"].(map[string]any)
	if totals["cost_nano"] != int64(5_625_000) || totals["savings_nano"] != int64(300_000) {
		t.Fatalf("wrong totals cost/savings: %#v", totals)
	}
	breakdown := totals["cost_breakdown"].(map[string]any)
	if breakdown["requests"] != int64(2) ||
		breakdown["uncached_input_tokens"] != int64(300) ||
		breakdown["cached_input_tokens"] != int64(200) ||
		breakdown["audio_input_tokens"] != int64(500) ||
		breakdown["output_tokens"] != int64(100) ||
		breakdown["audio_duration_ms"] != int64(9000) ||
		breakdown["input_cost_nano"] != int64(750_000) ||
		breakdown["cached_input_cost_nano"] != int64(200_000) ||
		breakdown["audio_input_cost_nano"] != int64(3_000_000) ||
		breakdown["output_cost_nano"] != int64(1_000_000) ||
		breakdown["audio_duration_cost_nano"] != int64(675_000) {
		t.Fatalf("wrong audio cost breakdown: %#v", breakdown)
	}
	routeInfos := view["routes"].(map[string]usageRouteInfo)
	if !equalOptionalPrice(routeInfos[durRoute.Alias].AudioMinutePriceNano, &minutePrice) ||
		!equalOptionalPrice(routeInfos[tokRoute.Alias].AudioInputPriceNano, &audioInPrice) {
		t.Fatalf("missing audio prices in usage route info: %#v", routeInfos)
	}
}

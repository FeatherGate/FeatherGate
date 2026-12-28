package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Exercise the wire format, including omitted keys and explicit nulls, with
// the same 30 Shanghai days and clock as the console's usage regression suite.
const usageWindow = "from=2026-11-20T16:00:00.000Z&to=2026-12-20T10:30:00.000Z&bucket=auto&metric=cost"

type usageResponseJSON struct {
	Range            map[string]string
	Totals, Previous map[string]any
	Rows             []map[string]any
	Truncated        bool `json:"rows_truncated"`
	Options          map[string][]map[string]any
	Series           struct {
		Buckets []struct{ Start string }
		Groups  []struct {
			Value  string
			Points []map[string]any
		}
	}
}

func usageHTTPClient(t *testing.T, store *Store) func(string, string) usageResponseJSON {
	t.Helper()
	server := testServer(t, store)
	t.Cleanup(server.CloseUpstreams)
	admin, err := store.Admin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const session = "usage-test-session"
	if err := store.CreateSession(t.Context(), session, "synthetic", admin.SessionEpoch, "127.0.0.1", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	return func(name, params string) usageResponseJSON {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/admin/api/usage?"+usageWindow+"&"+params, nil)
		r.Host = server.cfg.AdminHost
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: session})
		w := httptest.NewRecorder()
		server.Handler().ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: HTTP %d: %s", name, w.Code, w.Body)
		}
		var v usageResponseJSON
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		// Optional local export of the unmodified response body. Never store
		// the session, request headers, or temporary SQLite database.
		if dir := os.Getenv("GATEWAY_USAGE_FIXTURE_DIR"); dir != "" && name != "" {
			if !filepath.IsAbs(dir) {
				t.Fatal("GATEWAY_USAGE_FIXTURE_DIR must be absolute")
			}
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, name+".json"), w.Body.Bytes(), 0600); err != nil {
				t.Fatal(err)
			}
		}
		return v
	}
}

func checkUsageNulls(t *testing.T, fields map[string]any, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if value, ok := fields[key]; !ok || value != nil {
			t.Errorf("expected %s: null, present=%t value=%v", key, ok, value)
		}
	}
}

func TestUsageHTTPContract(t *testing.T) {
	store := testStore(t)
	get := usageHTTPClient(t, store)
	empty := get("empty", "group=route")
	if empty.Rows == nil || len(empty.Rows) != 0 || empty.Previous["requests"] != 0.0 || len(empty.Series.Groups) != 1 ||
		empty.Series.Groups[0].Value != "__all__" || len(empty.Series.Groups[0].Points) != 30 {
		t.Fatal("empty view must retain its rows array, previous totals and unsplit series")
	}
	for _, dim := range usageDimensions {
		if options := empty.Options[dim]; options == nil || len(options) != 0 {
			t.Errorf("%s must have an empty options array", dim)
		}
	}
	checkUsageNulls(t, empty.Totals, "cost_nano", "savings_nano", "cost_breakdown", "success_rate",
		"duration_p50_ms", "duration_p95_ms", "duration_p99_ms", "ttft_p50_ms", "ttft_p95_ms", "ttft_p99_ms",
		"first_event_p50_ms", "first_event_p95_ms", "first_text_p50_ms", "first_text_p95_ms")
	if empty.Range["from"] != "2026-11-20T16:00:00Z" || empty.Range["to"] != "2026-12-20T10:30:00Z" ||
		empty.Range["previous_to"] != empty.Range["from"] || empty.Range["bucket"] != "day" ||
		len(empty.Series.Buckets) != 30 || empty.Series.Buckets[0].Start != "2026-11-21T00:00:00+08:00" {
		t.Fatalf("unexpected time range: %v", empty.Range)
	}

	if split := get("", "group=route&split=model"); split.Series.Groups == nil || len(split.Series.Groups) != 0 {
		t.Fatal("empty split series must have an empty groups array")
	}
	key, paid, free := seedUsageContract(t, store)
	checkUsageMixed(t, get("mixed", "group=route"), key, paid, free)

	unknown := get("unpriced", "group=route&model=unpriced")
	if unknown.Totals["unpriced_successes"] != 1.0 || unknown.Totals["paid_requests"] != 1.0 || unknown.Totals["priced_requests"] != 0.0 ||
		len(unknown.Options["model"]) != 4 || unknown.Previous["requests"] != 0.0 {
		t.Fatal("filter must keep range-wide options and exclude the other model's previous request")
	}
	checkUsageNulls(t, unknown.Totals, "cost_nano", "savings_nano", "cost_breakdown")
	running := get("running", "group=route&outcome=running")
	if running.Totals["requests"] != 1.0 || running.Totals["running"] != 1.0 {
		t.Fatal("expected one in-flight request")
	}
	checkUsageNulls(t, running.Totals, "success_rate", "cost_nano", "duration_p95_ms", "ttft_p95_ms")

	// Both models used the same route. Only "chat" existed in the previous period.
	nested := get("", "group=route&group2=model&route="+paid.Alias)
	if len(nested.Rows) != 2 || nested.Rows[0]["group2"] != "chat" || nested.Rows[0]["previous"] == nil ||
		nested.Rows[1]["group2"] != "unpriced" {
		t.Fatal("expected comparison by the complete group pair")
	}
	if _, exists := nested.Rows[1]["previous"]; exists {
		t.Fatal("the second model must not inherit the route's previous metrics")
	}
}

func seedUsageContract(t *testing.T, store *Store) (DownstreamKey, Route, Route) {
	t.Helper()
	ctx := t.Context()
	key, group := seedGateway(t, store, "https://one.invalid/v1", "https://two.invalid/v1")
	routes, err := store.GroupRoutes(ctx, group.ID)
	if err != nil || len(routes) != 2 {
		t.Fatalf("seed routes: count=%d err=%v", len(routes), err)
	}
	paid, free := routes[0], routes[1]
	paid, err = store.UpdateRoute(ctx, paid.ID, RouteInput{
		ProviderModelID: paid.ProviderModelID, Alias: paid.Alias, Enabled: true, PublicVisible: true, Capabilities: paid.Capabilities,
		CostType: "paid", InputPriceNano: int64ptr(1_000_000_000), OutputPriceNano: int64ptr(5_000_000_000),
		Pricing: &RoutePricing{CachedInputPriceNano: int64ptr(100_000_000)},
	})
	if err != nil {
		t.Fatal(err)
	}
	save := func(at time.Time, model string, record RequestRecord) {
		t.Helper()
		if err := store.ReserveRequest(ctx, key, model, record.ID, at); err != nil {
			t.Fatal(err)
		}
		defer store.EndRequest(record.ID)
		if record.ActualRoute != nil {
			record.CostNano = ComputeCost(*record.ActualRoute, record.Usage)
		}
		record.TPSQuality = "unknown"
		if err := store.FinishRequest(ctx, record); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 20, 10, 30, 0, 0, time.UTC)
	save(now.Add(-40*24*time.Hour), "chat", RequestRecord{ID: "prior", ActualRoute: &paid, Success: true, HTTPStatus: 200, DurationMS: 90,
		Usage: Usage{Quality: "real", InputTokens: int64ptr(1_000), OutputTokens: int64ptr(10)}})
	save(now.Add(-48*time.Hour), "chat", RequestRecord{ID: "stream", ActualRoute: &paid, Success: true, HTTPStatus: 200, DurationMS: 100, TTFTMS: int64ptr(60),
		Telemetry: &requestTelemetry{endpoint: "/v1/chat/completions", deliveryMode: "native_stream", streamOutcome: "complete", firstEvent: int64ptr(25), firstVisibleText: int64ptr(60)},
		Usage:     Usage{Quality: "real", InputTokens: int64ptr(1_000_000), CachedInputTokens: int64ptr(600_000), OutputTokens: int64ptr(1_000)}})
	save(now.Add(-time.Hour), "free", RequestRecord{ID: "free", ActualRoute: &free, Success: true, HTTPStatus: 200, DurationMS: 200,
		Usage: Usage{Quality: "real", InputTokens: int64ptr(50), OutputTokens: int64ptr(5)}})
	save(now.Add(-time.Minute), "unpriced", RequestRecord{ID: "unpriced", ActualRoute: &paid, Success: true, HTTPStatus: 200, DurationMS: 300,
		Usage: Usage{Quality: "estimated", InputTokens: int64ptr(90), OutputTokens: int64ptr(10)}})
	save(now.Add(-time.Minute), "rejected", RequestRecord{ID: "failed", HTTPStatus: 400, FinalError: "invalid_request", Usage: Usage{Quality: "unknown"}})
	for _, id := range []string{"running", "interrupted"} {
		if err := store.reservePlaygroundRequest(ctx, "chat", id, now.Add(-time.Second), nil); err != nil {
			t.Fatal(err)
		}
	}
	store.EndRequest("interrupted")
	t.Cleanup(func() { store.EndRequest("running") })
	return key, paid, free
}

func checkUsageMixed(t *testing.T, v usageResponseJSON, key DownstreamKey, paid, free Route) {
	t.Helper()
	totals := v.Totals
	if totals["requests"] != 6.0 || totals["success_rate"] != 0.6 || totals["interrupted"] != 1.0 ||
		totals["cost_nano"] != 465_000_000.0 || totals["savings_nano"] != 540_000_000.0 || totals["priced_requests"] != 2.0 ||
		totals["duration_p50_ms"] != 100.0 || totals["duration_p99_ms"] != 300.0 || totals["ttft_p50_ms"] != 60.0 ||
		totals["first_event_p95_ms"] != 25.0 || totals["first_text_p95_ms"] != 60.0 {
		t.Fatalf("mixed totals: %v", totals)
	}
	breakdown, ok := totals["cost_breakdown"].(map[string]any)
	if !ok || breakdown["requests"] != 1.0 || breakdown["cached_input_cost_nano"] != 60_000_000.0 ||
		v.Previous["savings_nano"] != 0.0 || v.Previous["cost_breakdown"] == nil {
		t.Fatal("expected one priced breakdown and an explicit zero saving in the previous period")
	}
	rows := map[any]map[string]any{}
	for _, row := range v.Rows {
		rows[row["group"]] = row
	}
	if rows[paid.Alias]["previous"] == nil || rows[free.Alias]["cost_nano"] != 0.0 || rows["__none__"]["duration_p50_ms"] != 0.0 {
		t.Fatal("missing comparison, free cost or measured zero duration")
	}
	if _, exists := rows[free.Alias]["previous"]; exists {
		t.Fatal("new groups must omit previous")
	}
	checkUsageNulls(t, rows[free.Alias], "savings_nano", "cost_breakdown")
	// A zero in this expectation means the id field must be absent.
	for dim, expected := range map[string]map[string]int64{
		"key":      {key.Name: key.ID, "Playground": 0},
		"route":    {paid.Alias: paid.ID, free.Alias: free.ID, "__none__": 0},
		"provider": {paid.ProviderName: paid.ProviderID, free.ProviderName: free.ProviderID, "__none__": 0},
		"model":    {"chat": 0, "free": 0, "rejected": 0, "unpriced": 0},
	} {
		for _, option := range v.Options[dim] {
			value, _ := option["value"].(string)
			id, present := option["id"]
			want, known := expected[value]
			if !known || present != (want > 0) || (present && id != float64(want)) {
				t.Errorf("wrong id for %s: %v", dim, option)
			}
			delete(expected, value)
		}
		if len(expected) != 0 {
			t.Errorf("missing options for %s: %v", dim, expected)
		}
	}
}

func TestUsageHTTPTruncation(t *testing.T) {
	store := testStore(t)
	get := usageHTTPClient(t, store)
	start := time.Date(2026, 11, 20, 16, 0, 0, 0, time.UTC)
	for i := 1; i <= 501; i++ {
		model := fmt.Sprintf("model-%03d", i)
		insertUsageRow(t, store, usageFixtureRow{id: model, key: "fixture", model: model, source: "api", started: start, success: true, duration: 10})
		if i == 500 {
			if v := get("", "group=model"); v.Truncated || len(v.Rows) != 500 {
				t.Fatal("exactly 500 groups should not be marked truncated")
			}
		}
	}
	v := get("truncated", "group=model")
	if !v.Truncated || len(v.Rows) != 500 || v.Rows[499]["group"] != "model-500" ||
		v.Totals["requests"] != 501.0 || len(v.Options["model"]) != 501 || len(v.Series.Groups) != 1 ||
		len(v.Series.Groups[0].Points) == 0 || v.Series.Groups[0].Points[0]["requests"] != 501.0 {
		t.Fatal("the 500-row limit must apply to the table alone")
	}
}

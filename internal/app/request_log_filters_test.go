package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"
)

type requestFilterPage struct {
	Total int
	Items []struct{ ID, State string }
}

func (page requestFilterPage) ids() []string {
	ids := make([]string, len(page.Items))
	for i, item := range page.Items {
		ids[i] = item.ID
	}
	return ids
}

func requestFilterClient(t *testing.T, s *Store) func(string) requestFilterPage {
	t.Helper()
	call := adminActionClient(t, s)
	return func(params string) requestFilterPage {
		t.Helper()
		w := call(http.MethodGet, "requests?"+params)
		var page requestFilterPage
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &page) != nil || page.Items == nil {
			t.Fatalf("requests?%s: HTTP %d, expected a page of requests, got %s", params, w.Code, w.Body)
		}
		return page
	}
}

func TestRequestLogUsageFilters(t *testing.T) {
	store := testStore(t)
	key, paid, free := seedUsageContract(t, store)
	// Give the stream a distinct effort and make the failure depend on the
	// last dispatched attempt. The later skipped attempt is not the cause.
	if _, err := store.DB().Exec(`UPDATE request_logs SET reasoning_json='{"effective_effort":"high"}' WHERE id='stream';
        UPDATE request_logs SET final_error='all_routes_failed',attempts_json='[{"diagnostics":{"error_code":"upstream_idle_timeout"}},{"status":"skipped"}]' WHERE id='failed'`); err != nil {
		t.Fatal(err)
	}
	logs := requestFilterClient(t, store)
	usage := usageHTTPClient(t, store)
	const window = usageWindow + "&end_exclusive=true&"
	checks := []struct {
		dimension, value string
		ids              []string
	}{
		{"key", key.Name, []string{"stream", "free", "unpriced", "failed"}},
		{"key", "Playground", []string{"running", "interrupted"}},
		{"model", "chat", []string{"stream", "running", "interrupted"}},
		{"route", paid.Alias, []string{"stream", "unpriced"}},
		{"route", free.Alias, []string{"free"}},
		{"route", "__none__", []string{"failed", "running", "interrupted"}},
		{"provider", paid.ProviderName, []string{"stream", "unpriced"}},
		{"provider", "__none__", []string{"failed", "running", "interrupted"}},
		{"source", "api", []string{"stream", "free", "unpriced", "failed"}},
		{"source", "playground", []string{"running", "interrupted"}},
		{"source", "unrecognized", nil},
		{"cost_type", "free", []string{"free"}},
		{"cost_type", "paid", []string{"stream", "unpriced"}},
		{"cost_type", "none", []string{"failed", "running", "interrupted"}},
		{"outcome", "success", []string{"stream", "free", "unpriced"}},
		{"outcome", "failure", []string{"failed"}},
		{"outcome", "running", []string{"running"}},
		{"outcome", "interrupted", []string{"interrupted"}},
		{"outcome", "unrecognized", nil},
		{"endpoint", "/v1/chat/completions", []string{"stream"}},
		{"endpoint", "unknown", []string{"free", "unpriced", "failed", "running", "interrupted"}},
		{"delivery", "native_stream", []string{"stream"}},
		{"delivery", "unknown", []string{"free", "unpriced", "failed", "running", "interrupted"}},
		{"stream_outcome", "complete", []string{"stream"}},
		{"stream_outcome", "none", []string{"free", "unpriced", "failed", "running", "interrupted"}},
		{"effort", "high", []string{"stream"}},
		{"effort", "unspecified", []string{"free", "unpriced", "failed", "running", "interrupted"}},
		{"failure_kind", "none", []string{"stream", "free", "unpriced", "running"}},
		{"failure_kind", "other", []string{"interrupted"}},
		{"failure_kind", "timeout_idle", []string{"failed"}},
	}
	mapped := map[string]string{"key": "key_name", "route": "route_alias", "provider": "provider_name"}
	for _, check := range checks {
		name := check.dimension
		if mapped[name] != "" {
			name = mapped[name]
		}
		value := "=" + url.QueryEscape(check.value)
		q := name + value
		page := logs(window + q)
		got := page.ids()
		slices.Sort(got)
		slices.Sort(check.ids)
		if page.Total != len(check.ids) || !slices.Equal(got, check.ids) {
			t.Errorf("%s: total %d ids %v, want %v", q, page.Total, got, check.ids)
		}
		if want := usage("", "end_exclusive=true&"+check.dimension+value).Totals["requests"]; want != float64(page.Total) {
			t.Errorf("%s: total %d, usage reports %v", q, page.Total, want)
		}
	}
	for _, state := range []string{"running", "interrupted"} {
		page := logs(window + "outcome=" + state)
		if len(page.Items) != 1 || page.Items[0].State != state {
			t.Errorf("%s page: %+v", state, page)
		}
	}
	for _, check := range []struct {
		query string
		count int
	}{
		{"success=false", 3},
		{"success=false&outcome=failure", 1},
		{"success=true&outcome=failure", 0},
		{"outcome=interrupted&failure_kind=none", 0},
		{"outcome=running&failure_kind=none", 1},
		{"outcome=failure&failure_kind=other", 0},
		{"outcome=success&source=api&delivery=native_stream&endpoint=%2Fv1%2Fchat%2Fcompletions&stream_outcome=complete&cost_type=paid&effort=high&failure_kind=none&model=chat&key_name=test&route_alias=route-1&provider_name=p1", 1},
		{fmt.Sprintf("key_id=%d&provider_id=%d&route_id=%d&key_name=test&model=chat&success=true", key.ID, paid.ProviderID, paid.ID), 1},
		{fmt.Sprintf("route_id=%d&route_alias=%s", paid.ID, free.Alias), 0},
	} {
		if page := logs(window + check.query); page.Total != check.count || len(page.Items) != check.count {
			t.Errorf("%s: got %+v, want %d matches", check.query, page, check.count)
		}
	}
}

func TestRequestLogEndExclusive(t *testing.T) {
	store := testStore(t)
	at := time.Date(2026, 12, 1, 16, 0, 0, 0, time.UTC)
	for i := range 3 {
		insertUsageRow(t, store, usageFixtureRow{id: fmt.Sprint(i), key: "test", model: "chat", source: "api", started: at.Add(time.Duration(i) * time.Millisecond), success: true})
	}
	logs := requestFilterClient(t, store)
	const bounds = "from=2026-12-01T16:00:00Z&to=2026-12-02T00:00:00.001%2B08:00"
	for _, check := range []struct {
		query string
		ids   []string
	}{
		{bounds, []string{"1", "0"}},
		{bounds + "&end_exclusive=false", []string{"1", "0"}},
		{bounds + "&end_exclusive=true", []string{"0"}},
		{"from=&to=", []string{"2", "1", "0"}},
		{"from=2026-12-01T16:00:00Z&to=2026-12-01T16:00:00Z", []string{"0"}},
		{"from=2026-12-01T16:00:00.000001Z&to=2026-12-01T16:00:00.001001Z&end_exclusive=true", []string{"1"}},
	} {
		if got := logs(check.query); !slices.Equal(got.ids(), check.ids) || got.Total != len(check.ids) {
			t.Errorf("%s: got %+v, want %v", check.query, got, check.ids)
		}
	}
}

func TestRequestLogInvalidFilters(t *testing.T) {
	call := adminActionClient(t, testStore(t))
	for _, query := range []string{"key_id=abc", "group_id=-1", "provider_id=0", "route_id=1&route_id=2", "key_id=99999999999999999999", "http_status=0", "http_status=no", "success=maybe", "fallback=2", "distinct_names=1", "distinct_names=true&distinct_names=false"} {
		w := call("GET", "requests?"+query)
		var body struct{ Error struct{ Code string } }
		if w.Code != 400 || json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Error.Code != "invalid_request_filter" {
			t.Errorf("invalid filter %s returned HTTP %d", query, w.Code)
		}
	}
}

func TestRequestLogInvalidTimeRange(t *testing.T) {
	call := adminActionClient(t, testStore(t))
	for _, query := range []string{
		"end_exclusive=", "end_exclusive=1", "end_exclusive=TRUE", "end_exclusive=yes",
		"end_exclusive=true&end_exclusive=false", "from=invalid", "to=2026-12-01", "to=&to=invalid",
		"from=2026-12-02T00:00:00Z&to=2026-12-01T00:00:00Z",
		"from=2026-12-02T00:00:00Z&to=2026-12-02T00:00:00Z&end_exclusive=true",
	} {
		w := call("GET", "requests?"+query)
		var body struct{ Error struct{ Code string } }
		if w.Code != http.StatusBadRequest || json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Error.Code != "invalid_time_range" {
			t.Errorf("%s: got HTTP %d, body %s, want 400 invalid_time_range", query, w.Code, w.Body)
		}
	}
}

func TestRequestLogSnapshotNamesAndCurrentCostType(t *testing.T) {
	ctx := t.Context()
	store := testStore(t)
	key, paid, _ := seedUsageContract(t, store)
	logs := requestFilterClient(t, store)
	usage := usageHTTPClient(t, store)
	check := func(cost string) {
		t.Helper()
		filter := "&key_name=test&route_alias=route-1&provider_name=p1&cost_type=" + cost
		if page := logs(usageWindow + filter); page.Total != 2 || !slices.Equal(page.ids(), []string{"unpriced", "stream"}) {
			t.Errorf("saved names, cost_type=%s: %+v", cost, page)
		}
		if n := usage("", "key=test&route=route-1&provider=p1&cost_type="+cost).Totals["requests"]; n != 2.0 {
			t.Errorf("saved names, cost_type=%s: usage reports %v", cost, n)
		}
	}
	// A name change only affects later records. Repricing applies to all
	// requests still associated by ID, including a previously billed one.
	if _, err := store.UpdateRoute(ctx, paid.ID, RouteInput{ProviderModelID: paid.ProviderModelID, Alias: "renamed", CostType: "unknown", Capabilities: paid.Capabilities}); err != nil {
		t.Fatal(err)
	}
	check("unknown")
	if page := logs(usageWindow + "&route_alias=renamed"); page.Total != 0 {
		t.Errorf("new alias matched old requests: %+v", page)
	}
	if err := store.DeleteKey(ctx, key.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteProvider(ctx, paid.ProviderID); err != nil {
		t.Fatal(err)
	}
	check("none")
	for _, q := range []string{fmt.Sprint("key_id=", key.ID), fmt.Sprint("provider_id=", paid.ProviderID), fmt.Sprint("route_id=", paid.ID), "route_alias=route-1&cost_type=paid", "route_alias=route-1&provider_name=__none__"} {
		if page := logs(usageWindow + "&" + q); page.Total != 0 || len(page.Items) != 0 {
			t.Errorf("%s still matched a deleted association: %+v", q, page)
		}
	}
}

func TestRequestLogFilterBeforePagination(t *testing.T) {
	store := testStore(t)
	// All rows start in the same millisecond. One of every three matches
	// both classifiers and the SQL filters, including on the last page.
	if _, err := store.DB().Exec(`WITH RECURSIVE seq(n) AS (VALUES(0) UNION ALL SELECT n+1 FROM seq WHERE n<99)
        INSERT INTO request_logs(id,downstream_key_name,client_model,started_at,duration_ms,success,http_status,final_error,reasoning_json,attempts_json)
        SELECT printf('row-%03d',n),'key','chat',123,1,0,502,'all_routes_failed',
        CASE WHEN n%3=1 THEN '{"effective_effort":"low"}' ELSE '{"effective_effort":"high"}' END,
        CASE WHEN n%3=2 THEN '[]' ELSE '[{"diagnostics":{"error_code":"upstream_timeout","error_stage":"connect"}}]' END FROM seq;
        INSERT INTO request_telemetry(request_id,endpoint,delivery_mode,stream_outcome)
        SELECT id,'/v1/responses','native_stream','failed_before_stream' FROM request_logs WHERE id<>'row-099';`); err != nil {
		t.Fatal(err)
	}
	logs := requestFilterClient(t, store)
	for _, extra := range []string{"", "&effort=high&failure_kind=timeout_connect"} {
		var want []string
		for i := 98; i >= 0; i-- {
			if extra == "" || i%3 == 0 {
				want = append(want, fmt.Sprintf("row-%03d", i))
			}
		}
		for offset := 0; offset < len(want)+30; offset += 30 {
			query := fmt.Sprintf("limit=30&offset=%d&outcome=failure&http_status=502&delivery=native_stream%s", offset, extra)
			page := logs(query)
			ids := want[min(offset, len(want)):min(offset+30, len(want))]
			if page.Total != len(want) || !slices.Equal(page.ids(), ids) {
				t.Errorf("%s: total %d ids %v, want total %d ids %v", query, page.Total, page.ids(), len(want), ids)
			}
		}
	}
}

func TestRequestLogLegacyOrMalformedAudit(t *testing.T) {
	store := testStore(t)
	insertUsageRow(t, store, usageFixtureRow{id: "legacy", key: "key", model: "chat", source: "api", started: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)})
	if _, err := store.DB().Exec(`UPDATE request_logs SET attempts_json='[', reasoning_json='{"effective_effort":';
        INSERT INTO request_telemetry(request_id,endpoint,delivery_mode,stream_outcome) VALUES('legacy','','','')`); err != nil {
		t.Fatal(err)
	}
	query := "effort=unspecified&failure_kind=other&endpoint=unknown&delivery=unknown&stream_outcome=none"
	if page := requestFilterClient(t, store)(query); page.Total != 1 || !slices.Equal(page.ids(), []string{"legacy"}) {
		t.Errorf("malformed audit and empty telemetry: %+v", page)
	}
	if n := usageHTTPClient(t, store)("", query).Totals["requests"]; n != 1.0 {
		t.Errorf("usage reports %v", n)
	}
}

func TestRequestLogInFlightSnapshot(t *testing.T) {
	ctx := t.Context()
	s := testStore(t)
	if err := s.reservePlaygroundRequest(ctx, "chat", "active", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	err := s.withRequestSnapshot(ctx, func(db requestSnapshot) error {
		ordinary, err := db.selectLogPage(ctx, LogFilter{Limit: 30})
		if err != nil {
			return err
		}
		page, err := db.selectLogPage(ctx, LogFilter{Outcome: "running", Limit: 30})
		if err != nil {
			return err
		}
		if err := s.FinishRequest(ctx, RequestRecord{ID: "active", Success: true, HTTPStatus: 200}); err != nil {
			return err
		}
		// The handler is still in flight, but a new query must prioritize
		// the completed status already visible to its read snapshot.
		if newer, err := s.ListRequestLogs(ctx, LogFilter{Outcome: "running"}); err != nil || newer["total"] != 0 {
			t.Fatalf("completed request reported as live: %v %v", newer, err)
		}
		s.EndRequest("active")
		all, err := db.readLogPage(ctx, ordinary)
		if err != nil {
			return err
		}
		if all["items"].([]map[string]any)[0]["state"] != "running" {
			t.Error("unfiltered list lost the state of an in-flight request")
		}
		older, err := db.readLogPage(ctx, page)
		if err != nil {
			return err
		}
		items := older["items"].([]map[string]any)
		if older["total"] != 1 || len(items) != 1 || items[0]["state"] != "running" {
			t.Fatalf("page changed after count: %v", older)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDistinctReportNames(t *testing.T) {
	s := testStore(t)
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	previous := at.Add(-30 * 24 * time.Hour)
	for i, name := range []string{"", "__none__", "~__none__", "~~__none__", "~regular"} {
		for _, instant := range []time.Time{at, previous} {
			id := fmt.Sprintf("%d-%d", i, instant.Month())
			if _, err := s.db.ExecContext(t.Context(), `INSERT INTO request_logs
				(id,downstream_key_name,client_model,actual_route_alias,provider_name,success,http_status,started_at,duration_ms)
				VALUES (?,'__none__','~__none__',?,?,1,200,?,1)`, id, name, name, instant.UnixMilli()); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, values := range [][]string{{"1"}, {""}, {"true", "false"}} {
		if _, err := ParseUsageQuery(url.Values{"distinct_names": values}, at, s.shanghai); err == nil {
			t.Fatalf("accepted invalid name mode: %q", values)
		}
	}
	usage, logs := usageHTTPClient(t, s), requestFilterClient(t, s)
	const mode = "distinct_names=true&"
	for _, names := range [][2]string{{"route", "route_alias"}, {"provider", "provider_name"}} {
		group, filter := names[0], names[1]
		page := usage("", mode+"group="+group+"&split="+group)
		if len(page.Rows) != 5 || len(page.Options[group]) != 5 || len(page.Series.Groups) != 5 {
			t.Errorf("%s merged a real name with missing data", group)
		}
		for i, value := range []string{"__none__", "~__none__", "~~__none__", "~~~__none__", "~regular"} {
			report := usage("", mode+"group="+group+"&"+group+"="+value)
			if len(report.Rows) != 1 || report.Rows[0]["group"] != value || report.Totals["requests"] != 1.0 || report.Previous["requests"] != 1.0 {
				t.Errorf("%s=%q: incorrect current or previous period", group, value)
			}
			page := logs(usageWindow + "&" + mode + filter + "=" + value)
			if page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != fmt.Sprintf("%d-12", i) {
				t.Errorf("%s=%q: matched %v", filter, value, page.ids())
			}
		}
		if usage("", group+"=__none__").Totals["requests"] != 2.0 || logs(usageWindow+"&"+filter+"=__none__").Total != 2 {
			t.Errorf("%s: old clients lost the combined filter", group)
		}
	}
	if usage("", mode+"key=__none__&model=~__none__").Totals["requests"] != 5.0 {
		t.Fatal("model or key names were reinterpreted")
	}
}

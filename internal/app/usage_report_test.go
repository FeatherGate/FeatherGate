package app

import (
	"context"
	"database/sql"
	"reflect"
	"testing"
	"time"
)

func TestUsageOtherMergesRawMeasurements(t *testing.T) {
	start := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	q := UsageQuery{Group: "model", Split: "key", Top: 1, Metric: "requests"}
	report := newUsageReport(q, "hour", start, start.Add(-time.Hour), time.Hour, 1)
	var expected usageAgg
	for i, name := range []string{"first", "first", "first", "second", "third", "third"} {
		r := usageRow{started: start.UnixMilli() + int64(i), success: true, finished: true, costKnown: true, cost: int64(7 * i), duration: int64(i * i), input: int64(100 + i), output: 11, cached: 32, reasoning: 5, savings: int64(i)}
		r.dims[dimKey], r.dims[dimOutcome], r.dims[dimCostType] = name, "success", "paid"
		r.breakdown = &CostBreakdown{InputCostNano: 14, OutputCostNano: 8, CachedInputTokens: 32, AudioDurationMS: 19, AudioDurationCostNano: 2}
		r.ttft = sql.NullInt64{Int64: int64(i * 10), Valid: i%2 == 0}
		r.firstEvent = sql.NullInt64{Int64: int64(i * 2), Valid: true}
		r.firstText = sql.NullInt64{Int64: int64(i * 3), Valid: i%2 == 1}
		if i == 4 {
			r.success = false
			r.dims[dimOutcome] = "failure"
			r.costKnown = false
			r.breakdown = nil
		}
		report.add(&r, false)
		if name != "first" {
			expected.add(&r)
		}
	}
	groups, err := report.rankedSeries(t.Context())
	if err != nil || len(groups) != 2 || groups[1]["value"] != usageOtherValue {
		t.Fatalf("tail group missing: %v", err)
	}
	got := groups[1]["points"].([]map[string]any)[0]
	if want := expected.json(); !reflect.DeepEqual(got, want) {
		t.Fatalf("other differs from aggregating original samples: %v vs %v", got, want)
	}
}

func TestUsageResultDoesNotNeedConnection(t *testing.T) {
	s := testStore(t)
	s.db.SetMaxOpenConns(1)
	q, err := ParseUsageQuery(nil, time.Now(), s.shanghai)
	if err != nil {
		t.Fatal(err)
	}
	var report *usageReport
	if err = s.withRequestSnapshot(t.Context(), func(db requestSnapshot) error {
		var readErr error
		report, readErr = s.readUsageReport(t.Context(), db, q)
		return readErr
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := report.result(ctx); err != context.Canceled {
		t.Fatal("ignored cancellation before rendering")
	}
	bounded, stop := context.WithTimeout(t.Context(), 2*time.Second)
	defer stop()
	conn, err := s.db.Conn(bounded)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err = report.result(bounded); err != nil {
		t.Fatal(err)
	}
}

func TestReportIndexesOnPopulatedStore(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	_, err := s.db.ExecContext(ctx, `WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<5000)
	INSERT INTO request_logs(id,downstream_key_name,client_model,success,http_status,started_at,duration_ms,final_error)
	SELECT 'request-'||n,'test','model-'||(n%10),n%11<>0,200,n,5,CASE WHEN n%11=0 THEN 'failed' ELSE '' END FROM seq`)
	if err != nil {
		t.Fatal(err)
	}
	check := func() {
		page, err := s.ListRequestLogs(ctx, LogFilter{Model: "model-3", Limit: 30})
		if err != nil || page["total"] != 500 {
			t.Fatalf("before/after indexing: %v", err)
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.ensureReportIndexes(canceled); err != context.Canceled {
		t.Fatalf("expected cancellation, got %v", err)
	}
	check()
	for range 2 {
		if err := s.ensureReportIndexes(ctx); err != nil {
			t.Fatal(err)
		}
		check()
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema WHERE type='index' AND name IN ('idx_request_logs_model_time','idx_request_logs_failure_time')`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("index count %d: %v", n, err)
	}
}

func TestUsageOtherLabelDistinctFromRealModel(t *testing.T) {
	q := UsageQuery{Group: "key", Split: "model", Top: 1, Metric: "requests"}
	at := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	v := newUsageReport(q, "day", at, at.AddDate(0, 0, -1), 24*time.Hour, 1)
	for _, name := range []string{"__other__", "__other__", "beta", "gamma"} {
		r := &usageRow{started: at.UnixMilli()}
		r.dims[dimModel] = name
		v.add(r, false)
	}
	series, err := v.rankedSeries(t.Context())
	if err != nil || len(series) != 2 || series[0]["value"] != usageOtherValue || series[0]["other"] != false ||
		series[1]["value"] != usageOtherValue || series[1]["other"] != true {
		t.Fatal("literal model name cannot be distinguished from the synthetic tail")
	}
}

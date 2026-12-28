package app

import (
	"context"
	"fmt"
	"net/url"
	"path/filepath"
	"testing"
	"time"
)

// Keep this fixture deterministic across revisions. Only the query is timed,
// not seeding, page rendering or JSON encoding. The fixture uses no upstream.
func usageBenchmarkStore(b *testing.B, n int) (*Store, time.Time) {
	b.Helper()
	s, err := OpenStore(filepath.Join(b.TempDir(), "bench.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { s.Close() })
	now := time.Date(2026, 12, 20, 10, 30, 0, 0, time.UTC)
	_, err = s.DB().ExecContext(b.Context(), `WITH RECURSIVE seq(i) AS (
		VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i < ?
	) INSERT INTO request_logs(id, downstream_key_name, client_model, success, http_status, started_at,
		duration_ms, input_tokens, output_tokens, provider_name, actual_route_alias, final_error, reasoning_json)
	SELECT 'bench-' || i, 'client-' || (i % 100), 'model-' || (i % 12),
		i % 13 <> 0, CASE WHEN i % 13 = 0 THEN 502 ELSE 200 END,
		? - i * 40000, 5 + (i * 67) % 1739, 1000, 300, 'provider-' || (i % 4), 'route-' || (i % 9),
		CASE WHEN i % 13 = 0 THEN 'upstream_connect_timeout' ELSE '' END,
		CASE WHEN i % 10 = 0 THEN '{"effective_effort":"high"}' ELSE NULL END FROM seq`, n, now.UnixMilli())
	if err != nil {
		b.Fatal(err)
	}
	if err := s.ensureReportIndexes(b.Context()); err != nil {
		b.Fatal(err)
	}
	return s, now
}

func BenchmarkUsageAnalytics(b *testing.B) {
	for _, n := range []int{10000, 50000} {
		b.Run(fmt.Sprintf("rows=%d", n), func(b *testing.B) {
			s, now := usageBenchmarkStore(b, n)
			for _, view := range []struct {
				name, query string
				want        int64
			}{
				{"default", "metric=cost", int64(n)},
				{"split", "group=model&group2=route&split=key&metric=tokens", int64(n)},
				{"filtered", "group=provider&effort=high", int64(n / 10)},
			} {
				b.Run(view.name, func(b *testing.B) {
					values, err := url.ParseQuery(view.query)
					if err != nil {
						b.Fatal(err)
					}
					values.Set("end_exclusive", "true")
					q, err := ParseUsageQuery(values, now, s.shanghai)
					if err != nil {
						b.Fatal(err)
					}
					ctx := b.Context()
					// Warm the OS and SQLite caches before measurements.
					if _, err = s.UsageAnalytics(ctx, q); err != nil {
						b.Fatal(err)
					}
					b.ReportAllocs()
					for b.Loop() {
						data, err := s.UsageAnalytics(ctx, q)
						if err != nil {
							b.Fatal(err)
						}
						if got := data["totals"].(map[string]any)["requests"]; got != view.want {
							b.Fatalf("requests %v, want %d", got, view.want)
						}
					}
				})
			}
		})
	}
}

func BenchmarkRequestLogFilter(b *testing.B) {
	s, _ := usageBenchmarkStore(b, 50000)
	const failures = 50000 / 13
	for _, tc := range []struct {
		name string
		f    LogFilter
		want int
	}{
		{"latest", LogFilter{Limit: 30}, 50000},
		{"model", LogFilter{Limit: 30, Model: "model-1"}, 4167},
		{"directError", LogFilter{Limit: 30, FailureKind: "timeout_connect"}, failures},
		{"effort", LogFilter{Limit: 30, Effort: "high"}, 5000},
		{"attempts", LogFilter{Limit: 30, FailureKind: "timeout_idle"}, failures},
	} {
		b.Run(tc.name, func(b *testing.B) {
			if tc.name == "attempts" {
				_, err := s.db.ExecContext(b.Context(), `UPDATE request_logs SET final_error='all_routes_failed',
					attempts_json='[{"diagnostics":{"error_code":"upstream_connect_timeout"}},{"diagnostics":{"error_code":"upstream_idle_timeout"}}]'
					WHERE success=0`)
				if err != nil {
					b.Fatal(err)
				}
			}
			b.ReportAllocs()
			for b.Loop() {
				page, err := s.ListRequestLogs(context.Background(), tc.f)
				if err != nil || page["total"] != tc.want || len(page["items"].([]map[string]any)) != 30 {
					b.Fatalf("bad log page: %v", err)
				}
			}
		})
	}
}

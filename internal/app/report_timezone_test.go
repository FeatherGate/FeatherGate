package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"
)

func TestReportZoneValidation(t *testing.T) {
	get := adminActionClient(t, testStore(t))
	for _, endpoint := range []string{"usage", "dashboard"} {
		for _, query := range []string{
			"timezone=", "timezone=UTC&timezone=UTC", "timezone=Local", "timezone=localtime", "timezone=%xx",
			"timezone=right/UTC", "timezone=posix/UTC", "timezone=posixrules", "timezone=Unknown/Place",
			"timezone=../UTC", "timezone=Asia//Tokyo", "timezone=/etc/localtime", "timezone=Asia%5CTokyo",
			"timezone=%2B24:00", "timezone=-05:60", "timezone=%2B5:45", "timezone=+02:00",
		} {
			w := get(http.MethodGet, endpoint+"?"+query)
			if w.Code != http.StatusBadRequest {
				t.Errorf("%s?%s: status %d", endpoint, query, w.Code)
			}
		}
	}
	for _, query := range []string{"all_time=", "all_time=1", "all_time=true&all_time=false"} {
		if w := get(http.MethodGet, "usage?"+query); w.Code != http.StatusBadRequest {
			t.Errorf("usage?%s: status %d", query, w.Code)
		}
	}
}

func TestDashboardTimeZoneSwitch(t *testing.T) {
	s := testStore(t)
	shanghai := s.shanghai
	get := adminActionClient(t, s)
	for _, zone := range []string{"UTC", "America/New_York", "+05:45", ""} {
		path, want := "dashboard", "Asia/Shanghai"
		if zone != "" {
			path, want = path+"?timezone="+url.QueryEscape(zone), zone
		}
		w := get(http.MethodGet, path)
		var out struct{ Timezone string }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Timezone != want || s.shanghai != shanghai {
			t.Fatalf("%s: status %d zone %q gateway %s", path, w.Code, out.Timezone, s.shanghai)
		}
	}
	// New York's spring Sunday starts at 05:00 UTC and ends at 04:00 UTC.
	now := time.Date(2026, 3, 8, 17, 0, 0, 0, time.UTC)
	sunday := time.Date(2026, 3, 8, 5, 0, 0, 0, time.UTC)
	monday := sunday.Add(23 * time.Hour)
	since := sunday.AddDate(0, 0, -6)
	_, group := seedGateway(t, s, "https://one.invalid/v1", "https://two.invalid/v1")
	routes, err := s.GroupRoutes(t.Context(), group.ID)
	if err != nil {
		t.Fatal(err)
	}
	for i, at := range []time.Time{since.Add(-time.Millisecond), since, sunday.Add(-time.Millisecond), sunday, sunday.Add(6 * time.Hour), monday.Add(-time.Millisecond), monday} {
		insertUsageRow(t, s, usageFixtureRow{id: fmt.Sprint(i), source: "api", started: at, input: 1, route: &routes[0]})
	}
	for _, tc := range []struct {
		zone, day string
		counts    [7]int64
	}{
		{"America/New_York", "2026-03-08", [7]int64{1, 0, 0, 0, 0, 1, 3}},
		{"UTC", "2026-03-08", [7]int64{2, 0, 0, 0, 0, 0, 3}},
		{"Asia/Shanghai", "2026-03-09", [7]int64{0, 0, 0, 0, 0, 3, 2}},
	} {
		loc, err := time.LoadLocation(tc.zone)
		if err != nil {
			t.Fatal(err)
		}
		v, err := s.dashboardIn(t.Context(), now.In(loc))
		if err != nil {
			t.Fatal(err)
		}
		days := v["days"].([]map[string]any)
		for i, want := range tc.counts {
			if days[i]["requests"] != want || days[i]["input_tokens"] != want {
				t.Errorf("%s day %d: %v want %d", tc.zone, i, days[i], want)
			}
		}
		rank := v["route_usage"].([]map[string]any)
		if days[6]["day"] != tc.day || v["today_requests"] != int(tc.counts[6]) ||
			len(rank) != 1 || rank[0]["value"] != int64(5) {
			t.Errorf("%s: today %v requests %v routes %v", tc.zone, days[6], v["today_requests"], v["route_usage"])
		}
	}
}

func TestUsageTimeZoneBucketsMatchLogs(t *testing.T) {
	for _, tc := range []struct {
		name, zone, bucket string
		edges              []string // one start per point plus the exclusive end
	}{
		{"spring", "America/New_York", "hour", []string{
			"2026-03-08T00:00:00-05:00", "2026-03-08T01:00:00-05:00", "2026-03-08T03:00:00-04:00", "2026-03-08T04:00:00-04:00"}},
		{"fall", "America/New_York", "hour", []string{
			"2026-11-01T00:00:00-04:00", "2026-11-01T01:00:00-04:00", "2026-11-01T01:00:00-05:00", "2026-11-01T02:00:00-05:00"}},
		{"second fold hour", "America/New_York", "hour", []string{
			"2026-11-01T01:00:00-05:00", "2026-11-01T02:00:00-05:00"}},
		{"half-hour transition", "Australia/Lord_Howe", "hour", []string{
			"2026-04-05T01:00:00+11:00", "2026-04-05T01:30:00+10:30", "2026-04-05T02:00:00+10:30", "2026-04-05T03:00:00+10:30"}},
		{"quarter hour offset", "Asia/Kathmandu", "hour", []string{
			"2026-03-08T00:00:00+05:45", "2026-03-08T01:00:00+05:45", "2026-03-08T02:00:00+05:45"}},
		{"short day", "America/New_York", "day", []string{
			"2026-03-08T00:00:00-05:00", "2026-03-09T00:00:00-04:00", "2026-03-10T00:00:00-04:00"}},
		{"long week", "America/New_York", "week", []string{
			"2026-10-26T00:00:00-04:00", "2026-11-02T00:00:00-05:00", "2026-11-09T00:00:00-05:00"}},
		{"rollback at midnight", "America/Santiago", "day", []string{
			"2026-04-04T00:00:00-03:00", "2026-04-05T00:00:00-04:00", "2026-04-06T00:00:00-04:00"}},
		{"missing midnight", "America/Sao_Paulo", "day", []string{
			"2018-11-03T00:00:00-03:00", "2018-11-04T01:00:00-02:00", "2018-11-05T00:00:00-02:00"}},
		{"skipped date", "Pacific/Apia", "day", []string{
			"2011-12-29T00:00:00-10:00", "2011-12-31T00:00:00+14:00", "2012-01-01T00:00:00+14:00"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testStore(t)
			get := adminActionClient(t, s)
			edges := make([]time.Time, len(tc.edges))
			for i, raw := range tc.edges {
				edge, err := time.Parse(time.RFC3339, raw)
				if err != nil {
					t.Fatal(err)
				}
				edges[i] = edge
				for _, d := range []time.Duration{-time.Millisecond, 0} {
					insertUsageRow(t, s, usageFixtureRow{id: fmt.Sprintf("edge-%d-%d", i, d), source: "api", started: edge.Add(d), input: int64(i)})
				}
			}
			last := len(edges) - 1
			start, end := edges[0].UTC(), edges[last].UTC()
			params := url.Values{"from": {start.Format(time.RFC3339)}, "to": {end.Format(time.RFC3339)},
				"bucket": {tc.bucket}, "timezone": {tc.zone}, "end_exclusive": {"true"}}
			w := get(http.MethodGet, "usage?"+params.Encode())
			var v usageResponseJSON
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &v) != nil || len(v.Series.Buckets) != last ||
				v.Totals["requests"] != float64(2*last) || v.Previous["requests"] != 1.0 ||
				v.Range["previous_from"] != start.Add(-end.Sub(start)).Format(time.RFC3339) {
				t.Fatalf("status %d buckets %v range %v requests %v previous %v", w.Code, v.Series.Buckets, v.Range, v.Totals["requests"], v.Previous["requests"])
			}
			for i, b := range v.Series.Buckets {
				point := v.Series.Groups[0].Points[i]
				window := url.Values{"from": {b.Start}, "to": {tc.edges[i+1]}, "end_exclusive": {"true"}}
				page := get(http.MethodGet, "requests?"+window.Encode())
				var logs requestFilterPage
				if b.Start != tc.edges[i] || point["requests"] != 2.0 || point["input_tokens"] != float64(2*i+1) ||
					page.Code != 200 || json.Unmarshal(page.Body.Bytes(), &logs) != nil || logs.Total != 2 {
					t.Errorf("bucket %d starts %s want %s, point=%v logs=%d", i, b.Start, tc.edges[i], point, logs.Total)
				}
			}
		})
	}
}

func TestUsageHTTPTimeZoneRange(t *testing.T) {
	s := testStore(t)
	get := adminActionClient(t, s)
	first := time.Date(2026, 12, 20, 17, 15, 0, 0, time.UTC)
	insertUsageRow(t, s, usageFixtureRow{id: "first", source: "api", started: first})
	const from = "2026-12-18T11:12:13.456789Z"
	const to = "2026-12-21T00:00:00.001Z"
	for _, tc := range []struct{ query, start, zone string }{
		{"", "2026-12-21T00:00:00+08:00", "Asia/Shanghai"},
		{"timezone=UTC", from, "UTC"},
		{"timezone=Asia/Shanghai", from, "Asia/Shanghai"},
		{"timezone=UTC&all_time=true", "2026-12-20T00:00:00Z", "UTC"},
		{"timezone=Asia/Tokyo&all_time=true", "2026-12-21T00:00:00+09:00", "Asia/Tokyo"},
		{"timezone=%2B05:45&all_time=true", "2026-12-20T00:00:00+05:45", "+05:45"},
		{"timezone=-03:30&all_time=false", from, "-03:30"},
	} {
		w := get(http.MethodGet, "usage?from="+from+"&to="+to+"&bucket=day&end_exclusive=true&"+tc.query)
		var got usageResponseJSON
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Range["from"] != tc.start ||
			got.Range["to"] != to || got.Range["timezone"] != tc.zone || got.Totals["requests"] != 1.0 {
			t.Errorf("%s: status %d range %v requests %v", tc.query, w.Code, got.Range, got.Totals["requests"])
		}
	}
	// Even "all time" may not widen a same-day partial range.
	later := first.Add(-time.Minute).Format(time.RFC3339)
	q, err := ParseUsageQuery(url.Values{"timezone": {"UTC"}, "all_time": {"true"}, "from": {later}}, first.Add(time.Minute), s.shanghai)
	if err != nil {
		t.Fatal(err)
	}
	v, err := s.UsageAnalytics(t.Context(), q)
	if err != nil || !v["range"].(map[string]any)["from"].(time.Time).Equal(q.From) {
		t.Fatalf("unexpected expansion: %v, %v", v["range"], err)
	}
}

func TestReportCrossMidnightFold(t *testing.T) {
	// St John's observed Sunday for one minute, then returned to Saturday
	// until the second midnight. Both days have non-contiguous traffic.
	s := testStore(t)
	loc, err := time.LoadLocation("America/St_Johns")
	if err != nil {
		t.Fatal(err)
	}
	first := time.Date(2010, 11, 7, 2, 30, 0, 0, time.UTC)
	for i, d := range []time.Duration{-time.Millisecond, 0, time.Minute, 15 * time.Minute, time.Hour} {
		insertUsageRow(t, s, usageFixtureRow{id: fmt.Sprint(i), source: "api", started: first.Add(d), input: int64(1 << i)})
	}
	for _, tc := range []struct {
		bucket   string
		from, to time.Duration
		want     []int64
	}{
		{"day", -24 * time.Hour, 25 * time.Hour, []int64{1 + 4 + 8, 2 + 16}},
		{"day", 0, 25 * time.Hour, []int64{4 + 8, 2 + 16}},
		{"day", time.Minute, time.Hour, []int64{4 + 8}},
		{"week", -24 * time.Hour, 25 * time.Hour, []int64{1 + 2 + 4 + 8 + 16}},
	} {
		q := UsageQuery{From: first.Add(tc.from), To: first.Add(tc.to), Timezone: loc, EndExclusive: true, Group: "key", Bucket: tc.bucket}
		v, err := s.UsageAnalytics(t.Context(), q)
		if err != nil {
			t.Fatal(err)
		}
		series := v["series"].(map[string]any)
		points := series["groups"].([]map[string]any)[0]["points"].([]map[string]any)
		if len(points) != len(tc.want) {
			t.Fatalf("%s from %s: got %d buckets, want %d", tc.bucket, q.From, len(points), len(tc.want))
		}
		for i, want := range tc.want {
			if got := points[i]["input_tokens"]; got != want {
				t.Errorf("%s from %s bucket %d: got %v tokens, want %d", tc.bucket, q.From, i, got, want)
			}
		}
	}
	for _, tc := range []struct {
		at               time.Time
		today, yesterday int64
	}{
		{first.Add(15 * time.Minute), 1 + 4 + 8, 0},
		{first.Add(time.Hour), 2 + 16, 1 + 4 + 8},
	} {
		v, err := s.dashboardIn(t.Context(), tc.at.In(loc))
		if err != nil {
			t.Fatal(err)
		}
		days := v["days"].([]map[string]any)
		if v["today_input_tokens"] != tc.today || days[5]["input_tokens"] != tc.yesterday || days[6]["input_tokens"] != tc.today {
			t.Errorf("at %s: today %v, days %v", tc.at, v["today_input_tokens"], days)
		}
	}
}

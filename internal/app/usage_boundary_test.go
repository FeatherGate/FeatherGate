package app

import (
	"context"
	"fmt"
	"net/url"
	"testing"
	"time"
)

func TestUsageEndBoundary(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	boundary := time.Date(2026, 12, 21, 0, 0, 0, 0, s.shanghai) // a Monday
	start := boundary.Add(-time.Hour)
	for i, at := range []time.Time{start.Add(-time.Millisecond), start, boundary.Add(-time.Millisecond), boundary, boundary.Add(time.Millisecond)} {
		id := fmt.Sprintf("edge-%d", i)
		if err := s.reservePlaygroundRequest(ctx, "edge", id, at, nil); err != nil {
			t.Fatal(err)
		}
		s.EndRequest(id)
	}
	for _, bucket := range []string{"hour", "day", "week"} {
		for _, tc := range []struct {
			mode          string
			from, to      time.Time
			want, buckets int
		}{
			{"true", start, boundary, 2, 1},
			{"true", boundary, boundary.Add(time.Hour), 2, 1},
			{"true", start, boundary.Add(time.Millisecond), 3, 2},
			{"true", start.Add(time.Nanosecond), boundary.Add(time.Nanosecond), 2, 2},
			{"false", start, boundary, 3, 2},
			{"", start, boundary, 3, 2},
		} {
			values := url.Values{"bucket": {bucket}, "from": {tc.from.Format(time.RFC3339Nano)}, "to": {tc.to.Format(time.RFC3339Nano)}}
			if tc.mode != "" {
				values.Set("end_exclusive", tc.mode)
			}
			q, err := ParseUsageQuery(values, boundary, s.shanghai)
			if err != nil {
				t.Fatal(err)
			}
			v, err := s.UsageAnalytics(ctx, q)
			if err != nil {
				t.Fatal(err)
			}
			points := v["series"].(map[string]any)["groups"].([]map[string]any)[0]["points"].([]map[string]any)
			var sum int64
			for _, p := range points {
				sum += p["requests"].(int64)
			}
			total := v["totals"].(map[string]any)["requests"].(int64)
			table := v["rows"].([]map[string]any)[0]["requests"].(int64)
			if total != int64(tc.want) || sum != total || table != total || len(points) != tc.buckets {
				t.Errorf("%s: totals=%d table=%d chart=%d buckets=%d, want %d records in %d buckets", values.Encode(), total, table, sum, len(points), tc.want, tc.buckets)
			}
		}
	}
	for _, bad := range [][]string{{"yes"}, {""}, {"true", "false"}} {
		if _, err := ParseUsageQuery(url.Values{"end_exclusive": bad}, boundary, s.shanghai); err == nil {
			t.Errorf("accepted invalid end_exclusive %v", bad)
		}
	}
}

func TestReadSnapshotReleasedOnCancel(t *testing.T) {
	s := testStore(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	const count = "SELECT count(*) FROM request_logs"
	readCount := func(db configDB, want int) {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, count).Scan(&n); err != nil || n != want {
			t.Fatalf("count=%d want=%d err=%v", n, want, err)
		}
	}
	err := withReadSnapshot(ctx, s.db, func(db configDB) error {
		readCount(db, 0)
		if err := s.reservePlaygroundRequest(ctx, "example", "during-read", time.Now(), nil); err != nil {
			return err
		}
		s.EndRequest("during-read")
		readCount(db, 0)
		cancel()
		return ctx.Err()
	})
	if err != context.Canceled {
		t.Fatalf("cancel: %v", err)
	}
	// Force reuse of the connection returned by the read.
	s.db.SetMaxOpenConns(1)
	if err := withReadSnapshot(t.Context(), s.db, func(db configDB) error {
		var n int
		if err := db.QueryRowContext(t.Context(), count).Scan(&n); err != nil {
			return err
		}
		if n != 1 {
			t.Fatalf("stale snapshot: %d", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestUsageBucketLimitCompatibility(t *testing.T) {
	s := testStore(t)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(usageMaxBuckets * time.Hour)
	for _, exclusive := range []bool{false, true} {
		q := UsageQuery{From: start, To: end, EndExclusive: exclusive, Group: "key", Metric: "requests", Bucket: "hour"}
		answer, err := s.UsageAnalytics(t.Context(), q)
		if err != nil {
			t.Fatal(err)
		}
		want := usageMaxBuckets
		if !exclusive {
			want++
		}
		if got := len(answer["series"].(map[string]any)["buckets"].([]map[string]any)); got != want {
			t.Fatalf("buckets %d want %d", got, want)
		}
		q.To = end.Add(time.Millisecond)
		if _, err = s.UsageAnalytics(t.Context(), q); err == nil {
			t.Fatal("expected the time bucket limit")
		}
	}
}

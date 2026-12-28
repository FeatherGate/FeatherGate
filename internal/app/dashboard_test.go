package app

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestDashboardFinishedDenominator(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	today := time.Date(2026, 12, 20, 0, 0, 0, 0, store.shanghai)
	reserve := func(id string, at time.Time) {
		t.Helper()
		if err := store.reservePlaygroundRequest(ctx, "model", id, at, nil); err != nil {
			t.Fatal(err)
		}
	}
	check := func(total, running, successes, incomplete int, rate any) {
		t.Helper()
		v, err := store.dashboardAt(ctx, today.UTC())
		if err != nil {
			t.Fatal(err)
		}
		for field, want := range map[string]any{
			"today_requests": total, "today_running": running, "running": running + 1,
			"today_finished": total - running, "today_successes": successes,
			"today_incomplete": incomplete, "today_success_rate": rate,
		} {
			if got, ok := v[field]; !ok || got != want {
				t.Errorf("%s=%v, want %v", field, got, want)
			}
		}
	}
	reserve("yesterday", today.Add(-time.Millisecond))
	check(0, 0, 0, 0, nil)
	for i := range 4 {
		reserve(fmt.Sprint(i), today)
	}
	check(4, 4, 0, 0, nil)
	for i := 4; i < 10; i++ {
		reserve(fmt.Sprint(i), today)
	}
	// The handler can still be returning after completion was recorded.
	for i := range 4 {
		if err := store.FinishRequest(ctx, RequestRecord{ID: fmt.Sprint(i), Success: true}); err != nil {
			t.Fatal(err)
		}
	}
	store.EndRequest("4") // interrupted
	check(10, 5, 4, 1, 0.8)
	if err := store.FinishRequest(ctx, RequestRecord{ID: "5", FinalError: "downstream_disconnected"}); err != nil {
		t.Fatal(err)
	}
	check(10, 4, 4, 2, float64(4)/6)
}

func TestDashboardShanghaiWeekAndGroupDenominator(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	// UTC is still in December, but Shanghai's new year has just started.
	now := time.Date(2026, 12, 31, 16, 0, 0, 0, time.UTC)
	start := now.AddDate(0, 0, -6)
	first, err := store.CreateGroup(ctx, "original", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	add := func(model string, at time.Time, groupID *int64) {
		t.Helper()
		if err := store.reservePlaygroundRequest(ctx, model, model, at, nil); err != nil {
			t.Fatal(err)
		}
		in, out := int64(10), int64(3)
		if err := store.FinishRequest(ctx, RequestRecord{
			ID: model, GroupID: groupID, Success: true, ActualRoute: &Route{Alias: "route"},
			Usage: Usage{InputTokens: &in, OutputTokens: &out},
		}); err != nil {
			t.Fatal(err)
		}
		store.EndRequest(model)
	}
	add("too-early", start.Add(-time.Millisecond), &first.ID)
	add("original", start, &first.ID)
	if _, err := store.UpdateGroup(ctx, first.ID, "renamed", true, false, nil); err != nil {
		t.Fatal(err)
	}
	add("renamed", now.Add(-time.Millisecond), &first.ID)
	for i := range 20 {
		group, err := store.CreateGroup(ctx, fmt.Sprintf("group-%d", i), nil, false)
		if err != nil {
			t.Fatal(err)
		}
		add(group.Name, now, &group.ID)
	}
	add("direct", now.AddDate(0, 0, 1).Add(-time.Millisecond), nil)
	add("tomorrow", now.AddDate(0, 0, 1), &first.ID)
	v, err := store.dashboardAt(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	days := v["days"].([]map[string]any)
	if len(days) != 7 {
		t.Fatalf("got %d days, want 7", len(days))
	}
	for i, count := range []int64{1, 0, 0, 0, 0, 1, 21} {
		day := days[i]
		if day["day"] != start.In(store.shanghai).AddDate(0, 0, i).Format(time.DateOnly) ||
			day["requests"] != count || day["input_tokens"] != count*10 || day["output_tokens"] != count*3 {
			t.Fatalf("day %d: %v", i, day)
		}
	}
	if v["today_requests"] != 21 || v["today_input_tokens"] != int64(210) || v["today_output_tokens"] != int64(63) || v["unknown_cost_requests"] != 21 {
		t.Fatalf("today requests=%v in=%v out=%v unpriced=%v", v["today_requests"], v["today_input_tokens"], v["today_output_tokens"], v["unknown_cost_requests"])
	}
	groups := v["group_share"].([]map[string]any)
	if v["group_total"] != int64(22) || len(groups) != 20 || groups[0]["value"] != int64(2) || groups[0]["label"] != "renamed" {
		t.Fatalf("group total=%v, groups=%v", v["group_total"], groups)
	}
	routes := v["route_usage"].([]map[string]any)
	if len(routes) != 1 || routes[0]["value"] != int64(23) {
		t.Fatalf("routes=%v", routes)
	}
	if err := store.DeleteGroup(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	after, err := store.dashboardAt(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if after["group_total"] != int64(20) {
		t.Fatal("deleted groups must not inflate current group share")
	}
}

func TestDashboardTrafficUsesOneSnapshotDuringCompletion(t *testing.T) {
	store := testStore(t)
	ctx := t.Context()
	today := time.Date(2026, 12, 20, 0, 0, 0, 0, store.shanghai)
	if err := store.reservePlaygroundRequest(ctx, "model", "live", today, nil); err != nil {
		t.Fatal(err)
	}
	// Finish on a second connection and end the handler before reading the original snapshot.
	before := map[string]any{}
	err := store.withRequestSnapshot(ctx, func(db requestSnapshot) error {
		var count int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM request_logs").Scan(&count); err != nil {
			return err
		}
		if err := store.FinishRequest(ctx, RequestRecord{ID: "live", Success: true}); err != nil {
			return err
		}
		store.EndRequest("live")
		return db.dashboardTraffic(ctx, today, today.AddDate(0, 0, 1), before)
	})
	if err != nil {
		t.Fatal(err)
	}
	if before["today_running"] != 1 || before["today_successes"] != 0 || before["today_incomplete"] != 0 || before["today_success_rate"] != nil {
		t.Fatalf("snapshot mixed in a later completion: %v", before)
	}
	after, err := store.dashboardAt(ctx, today)
	if err != nil {
		t.Fatal(err)
	}
	if after["today_running"] != 0 || after["today_successes"] != 1 || after["today_incomplete"] != 0 || after["today_success_rate"] != 1.0 {
		t.Fatalf("new snapshot missed the completion: %v", after)
	}
}

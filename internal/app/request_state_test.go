package app

import (
	"context"
	"testing"
	"time"
)

// A reserved request is listed as running until its handler ends; an unfinished row whose
// handler is gone (gateway restart) is interrupted; finished rows carry no state.
func TestRequestLogStateDistinguishesRunningInterruptedAndFinished(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	started := time.Now()
	for _, id := range []string{"running", "interrupted", "failed", "succeeded"} {
		if err := store.reservePlaygroundRequest(ctx, "model", id, started, nil); err != nil {
			t.Fatal(err)
		}
	}
	store.EndRequest("interrupted")
	if err := store.FinishRequest(ctx, RequestRecord{ID: "failed", HTTPStatus: 502}); err != nil {
		t.Fatal(err)
	}
	store.EndRequest("failed")
	if err := store.FinishRequest(ctx, RequestRecord{ID: "succeeded", Success: true, HTTPStatus: 200}); err != nil {
		t.Fatal(err)
	}
	store.EndRequest("succeeded")

	logs, err := store.ListRequestLogs(ctx, LogFilter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]any{}
	for _, item := range logs["items"].([]map[string]any) {
		states[item["id"].(string)] = item["state"]
		if item["id"] == "failed" && item["final_error"] != "request_failed" {
			t.Fatalf("failed row without error code: %#v", item)
		}
	}
	want := map[string]any{"running": "running", "interrupted": "interrupted", "failed": nil, "succeeded": nil}
	for id, state := range want {
		if states[id] != state {
			t.Fatalf("state[%s]=%v want %v (all %v)", id, states[id], state, states)
		}
	}

	dashboard, err := store.Dashboard(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Four rows today, one still running: the rate covers the three that ended.
	if dashboard["today_running"] != 1 || dashboard["today_success_rate"] != float64(1)/3 {
		t.Fatalf("running=%v rate=%v", dashboard["today_running"], dashboard["today_success_rate"])
	}
}

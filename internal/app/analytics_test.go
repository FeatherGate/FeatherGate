package app

import (
	"context"
	"testing"
	"time"
)

func TestUsageStatsAndFallbackFilter(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	started := time.Now().UTC().UnixMilli()
	insert := func(id string, success, fallback int, cost any) {
		t.Helper()
		_, err := s.db.ExecContext(ctx, `INSERT INTO request_logs(id,downstream_key_name,client_model,success,http_status,started_at,duration_ms,input_tokens,output_tokens,cost_nano,fallback_count) VALUES(?,?,?,?,?,?,?,?,?,?,?)`, id, "test-key", "general-chat", success, 200, started, 120, 10, 5, cost, fallback)
		if err != nil {
			t.Fatal(err)
		}
	}
	insert("known", 1, 0, int64(250))
	insert("unknown-fallback", 0, 1, nil)

	stats := usageView(t, s, nil)["totals"].(map[string]any)
	// The unpriced row failed: only successful requests can have a missing price.
	if stats["requests"] != int64(2) || stats["unpriced_successes"] != int64(0) || stats["cost_nano"] != int64(250) {
		t.Fatalf("unexpected usage summary: %#v", stats)
	}
	if stats["success_rate"] != float64(0.5) {
		t.Fatalf("unexpected success rate: %#v", stats["success_rate"])
	}

	fallback := true
	result, err := s.ListRequestLogs(ctx, LogFilter{Fallback: &fallback, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	items := result["items"].([]map[string]any)
	if len(items) != 1 || items[0]["id"] != "unknown-fallback" || items[0]["fallback_count"] != 1 {
		t.Fatalf("unexpected fallback result: %#v", result)
	}
	fallback = false
	result, err = s.ListRequestLogs(ctx, LogFilter{Fallback: &fallback, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	items = result["items"].([]map[string]any)
	if len(items) != 1 || items[0]["id"] != "known" {
		t.Fatalf("unexpected non-fallback result: %#v", result)
	}
}

func TestCleanupRetentionUsesConfiguredMetadataDays(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	if err := s.PutSetting(ctx, "retention", map[string]int{"metadata_days": 30}); err != nil {
		t.Fatal(err)
	}
	old := time.Now().AddDate(0, 0, -31).UTC().UnixMilli()
	_, err := s.db.ExecContext(ctx, `INSERT INTO request_logs(id,downstream_key_name,client_model,success,http_status,started_at,duration_ms) VALUES('old','test-key','general-chat',1,200,?,1)`, old)
	if err != nil {
		t.Fatal(err)
	}
	result, err := s.CleanupRetention(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result["logs_deleted"] != 1 {
		t.Fatalf("unexpected cleanup result: %#v", result)
	}
}

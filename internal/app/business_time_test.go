package app

import (
	"errors"
	"net/http"
	"testing"
	"time"
)

func TestDailyLimitLateReservationAcrossShanghaiMidnight(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	limit := 1
	key, err := s.CreateKey(ctx, KeyInput{Name: "daily", DailyLimit: &limit}, "test-daily-limit")
	if err != nil {
		t.Fatal(err)
	}

	// The request started before midnight but finished reading its body after
	// the first request of the new Shanghai day had already reserved a slot.
	midnight := time.Date(2026, 12, 31, 16, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		id      string
		offset  time.Duration
		limited bool
	}{
		{"midnight", 0, false},
		{"late", -time.Millisecond, false},
		{"late-again", -2 * time.Millisecond, true},
		{"after-midnight", time.Millisecond, true},
		{"next-day", 24 * time.Hour, false},
	} {
		err := s.ReserveRequest(ctx, key, "model", tc.id, midnight.Add(tc.offset))
		if err == nil {
			s.EndRequest(tc.id)
		}
		if tc.limited {
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.Status != http.StatusTooManyRequests || apiErr.Code != "daily_limit_exceeded" {
				t.Errorf("%s: expected daily limit error, got %v", tc.id, err)
			}
		} else if err != nil {
			t.Errorf("%s: unexpected reservation error: %v", tc.id, err)
		}
	}
}

func TestRetentionUsesShanghaiDaysAcrossHostDST(t *testing.T) {
	s := testStore(t)
	host, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	for _, start := range []time.Time{
		time.Date(2026, time.March, 7, 12, 30, 0, 0, host),
		time.Date(2026, time.October, 31, 12, 30, 0, 0, host),
	} {
		end := start.Add(24 * time.Hour)
		if got := s.retentionDate(start, 1); !got.Equal(end) {
			t.Errorf("content expiry from %v: got %v, want %v", start, got, end)
		}
		if got := s.retentionDate(end, -1); !got.Equal(start) {
			t.Errorf("metadata cutoff from %v: got %v, want %v", end, got, start)
		}
	}
}

// Exercise both deletion boundaries with a host clock crossing DST. Metadata
// expires strictly before the cutoff. Content expires at the specified instant.
func TestCleanupRetentionMillisecondBoundaries(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	if err := s.PutSetting(ctx, "retention", map[string]int{"metadata_days": 1}); err != nil {
		t.Fatal(err)
	}
	host, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, time.March, 8, 12, 30, 0, 321000000, host)
	cutoff := at.Add(-24 * time.Hour).UnixMilli()
	for _, row := range []struct {
		id      string
		start   int64
		expires any
	}{
		{"old", cutoff - 1, nil},
		{"boundary", cutoff, at.UnixMilli()},
		{"future", cutoff + 1, at.UnixMilli() + 1},
		{"expired", cutoff + 1, at.UnixMilli() - 1},
		{"permanent", cutoff + 1, nil},
	} {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO request_logs(id,downstream_key_name,client_model,success,http_status,started_at,duration_ms) VALUES(?,'test','model',1,200,?,1)`, row.id, row.start); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.ExecContext(ctx, `INSERT INTO request_contents(request_id,prompt_json,response_text,expires_at) VALUES(?,'{}','',?)`, row.id, row.expires); err != nil {
			t.Fatal(err)
		}
	}
	for i, token := range []string{"expires-now", "expires-later"} {
		if err := s.CreateSession(ctx, token, "test", 1, "127.0.0.1", at.Add(time.Duration(i)*time.Millisecond)); err != nil {
			t.Fatal(err)
		}
	}
	result, err := s.cleanupRetentionAt(ctx, at)
	if err != nil {
		t.Fatal(err)
	}
	if result["contents_deleted"] != 2 || result["logs_deleted"] != 1 {
		t.Fatalf("unexpected deletion counts: %v", result)
	}
	var remaining, expiry int64
	if err := s.db.QueryRowContext(ctx, `SELECT count(*),max(expires_at) FROM admin_sessions`).Scan(&remaining, &expiry); err != nil {
		t.Fatal(err)
	}
	if remaining != 1 || expiry != at.UnixMilli()+1 {
		t.Fatalf("session boundary count=%d expires=%d", remaining, expiry)
	}
	if marker, err := s.LastMaintenance(ctx, "last_cleanup"); err != nil || marker != at.UTC().Format(time.RFC3339) {
		t.Fatalf("cleanup marker=%q err=%v", marker, err)
	}
	var logs, contents string
	if err := s.db.QueryRowContext(ctx, `SELECT group_concat(id) FROM (SELECT id FROM request_logs ORDER BY id)`).Scan(&logs); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT group_concat(request_id) FROM (SELECT request_id FROM request_contents ORDER BY request_id)`).Scan(&contents); err != nil {
		t.Fatal(err)
	}
	if logs != "boundary,expired,future,permanent" || contents != "future,permanent" {
		t.Fatalf("retained logs=%s contents=%s", logs, contents)
	}
}

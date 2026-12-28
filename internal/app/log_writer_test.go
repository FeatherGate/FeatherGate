package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func logWriterStore(t *testing.T) (*Store, DownstreamKey) {
	t.Helper()
	s, err := OpenStore(filepath.Join(t.TempDir(), "logs.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	s.db.SetMaxOpenConns(1)
	one := 1
	key, err := s.CreateKey(t.Context(), KeyInput{Name: "fixture", DailyLimit: &one, SaveContent: true}, "log-writer-fixture")
	if err != nil {
		t.Fatal(err)
	}
	return s, key
}

// The wait counter makes the handoff deterministic even when an operation
// serializes its audit record before asking to write.
func queueLogWrites(t *testing.T, s *Store, writes ...func() error) (release func(), results func() []error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := s.logWriter.acquire(ctx); err != nil {
		t.Fatal(err)
	}
	release = sync.OnceFunc(s.logWriter.release)
	before := s.logWriter.waits.Load()
	errs := make([]error, len(writes))
	var group sync.WaitGroup
	for i, write := range writes {
		group.Go(func() { errs[i] = write() })
	}
	done := make(chan struct{})
	go func() { group.Wait(); close(done) }()
	t.Cleanup(func() { release(); <-done })
	waitMemory(t, func() bool { return s.logWriter.waits.Load() == before+uint64(len(writes)) })
	return release, func() []error {
		t.Helper()
		select {
		case <-done:
			return errs
		case <-time.After(3 * time.Second):
			t.Fatal("request writers did not return")
			return nil
		}
	}
}

func TestLogWriterCancelBeforeConnection(t *testing.T) {
	s, key := logWriterStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 8*time.Second)
	defer stop()
	at := time.Now()
	// Leave today's quota available to the canceled reservation and its retry.
	if err := s.ReserveRequest(ctx, key, "m", "live", at.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	defer s.EndRequest("live")
	record := RequestRecord{ID: "live", Success: true, HTTPStatus: 200, SaveContent: true}
	withTelemetry := record
	withTelemetry.Telemetry = &requestTelemetry{endpoint: loopbackEndpoint, deliveryMode: "nonstream"}
	blocked, cancel := context.WithCancel(ctx)
	defer cancel()
	before := s.db.Stats()
	release, results := queueLogWrites(t, s,
		func() error { return s.ReserveRequest(blocked, key, "m", "api", at) },
		func() error { return s.reservePlaygroundRequest(blocked, "m", "admin", at, &key) },
		func() error { return s.FinishRequest(blocked, record) },
		func() error { return s.FinishRequest(blocked, withTelemetry) },
	)
	// Authentication and a running-log snapshot can use the only connection.
	if stats := s.db.Stats(); stats.InUse != 0 || stats.WaitCount != before.WaitCount {
		t.Fatalf("waiting writes occupied the pool: %+v", stats)
	}
	if _, err := s.AuthenticateKey(ctx, "log-writer-fixture"); err != nil {
		t.Fatal(err)
	}
	if page, err := s.ListRequestLogs(ctx, LogFilter{Outcome: "running"}); err != nil || page["total"] != 1 {
		t.Fatalf("missing running request: %v %v", page, err)
	}
	cancel()
	for i, err := range results() {
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("write %d returned %v", i, err)
		}
	}
	if s.logWriter.waitNS.Load() == 0 {
		t.Fatal("canceled waits were not measured")
	}
	release()
	var logs, completed, telemetry, contents int
	err := s.db.QueryRowContext(ctx, `SELECT count(*),sum(success),(SELECT count(*) FROM request_telemetry),
		(SELECT count(*) FROM request_contents) FROM request_logs`).Scan(&logs, &completed, &telemetry, &contents)
	if err != nil || logs != 1 || completed != 0 || telemetry != 0 || contents != 0 {
		t.Fatalf("canceled writes persisted: %d/%d/%d/%d err=%v", logs, completed, telemetry, contents, err)
	}
	if err := s.FinishRequest(ctx, withTelemetry); err != nil {
		t.Fatal(err)
	}
	if err := s.ReserveRequest(ctx, key, "m", "api", at); err != nil {
		t.Fatal(err)
	}
	s.EndRequest("api")
}

func TestLogWriterContentFailureKeepsCompletion(t *testing.T) {
	s, key := logWriterStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER reject_content BEFORE INSERT ON request_contents
		BEGIN SELECT RAISE(ABORT, 'synthetic content failure'); END;`); err != nil {
		t.Fatal(err)
	}
	if err := s.ReserveRequest(ctx, key, "m", "first", time.Now()); err != nil {
		t.Fatal(err)
	}
	defer s.EndRequest("first")
	record := RequestRecord{ID: "first", Success: true, HTTPStatus: 200, SaveContent: true,
		Telemetry: &requestTelemetry{endpoint: loopbackEndpoint, deliveryMode: "nonstream"}}
	if err := s.FinishRequest(ctx, record); err == nil {
		t.Fatal("content failure was ignored")
	}
	var completed int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM request_logs l
		JOIN request_telemetry t ON t.request_id=l.id LEFT JOIN request_contents c ON c.request_id=l.id
		WHERE l.id='first' AND l.success=1 AND l.http_status=200 AND t.endpoint=? AND c.request_id IS NULL`,
		loopbackEndpoint).Scan(&completed)
	if err != nil || completed != 1 {
		t.Fatalf("lost the committed log or telemetry: count=%d err=%v", completed, err)
	}
	if err := s.reservePlaygroundRequest(ctx, "m", "next", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	s.EndRequest("next")
}

func TestLogWriterRevalidatesQueuedKeys(t *testing.T) {
	s, key := logWriterStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	at := time.Now()
	release, results := queueLogWrites(t, s,
		func() error { return s.ReserveRequest(ctx, key, "m", "api", at) },
		func() error { return s.reservePlaygroundRequest(ctx, "m", "admin", at, &key) },
	)
	if _, err := s.RotateKey(ctx, key.ID, "rotated-log-writer-fixture"); err != nil {
		t.Fatal(err)
	}
	release()
	errs := results()
	admissionAPIError(t, errs[0], 401, "invalid_api_key")
	admissionAPIError(t, errs[1], 409, "config_conflict")
	var logs int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM request_logs").Scan(&logs); err != nil || logs != 0 {
		t.Fatalf("stale authorization persisted %d logs: %v", logs, err)
	}
}

func TestLogWriterCommitFailureThenConcurrentQuota(t *testing.T) {
	s, key := logWriterStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	// Fail at COMMIT, after the request ID is registered as running.
	if _, err := s.db.ExecContext(ctx, `
		CREATE TABLE writer_parent(id INTEGER PRIMARY KEY);
		CREATE TABLE writer_child(id INTEGER REFERENCES writer_parent(id) DEFERRABLE INITIALLY DEFERRED);
		CREATE TRIGGER reject_log AFTER INSERT ON request_logs WHEN NEW.id='rollback'
		BEGIN INSERT INTO writer_child VALUES(1); END;`); err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	if err := s.ReserveRequest(ctx, key, "m", "rollback", at); err == nil {
		t.Fatal("deferred constraint did not fail")
	}
	s.inflightMu.RLock()
	_, leaked := s.inflight["rollback"]
	s.inflightMu.RUnlock()
	if leaked {
		t.Fatal("failed commit left a running request")
	}
	var writes [8]func() error
	for i := range writes {
		id := fmt.Sprintf("queued-%d", i)
		writes[i] = func() error {
			err := s.ReserveRequest(ctx, key, "m", id, at)
			if err == nil {
				s.EndRequest(id)
			}
			return err
		}
	}
	release, results := queueLogWrites(t, s, writes[:]...)
	release()
	winners := 0
	for _, err := range results() {
		if err == nil {
			winners++
		} else {
			admissionAPIError(t, err, 429, "daily_limit_exceeded")
		}
	}
	var logs int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM request_logs").Scan(&logs); err != nil || logs != 1 || winners != 1 {
		t.Fatalf("daily limit: winners=%d logs=%d err=%v", winners, logs, err)
	}
}

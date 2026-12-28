package app

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestRuntimeTimeoutsAvoidDatabaseOnRequestPath(t *testing.T) {
	store := testStore(t)
	if err := store.PutSetting(t.Context(), "timeouts", map[string]int{
		"connect": 11, "first_token": 12, "max_duration": 13, "stream_idle": 14, "request_body": 15,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStore(store.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	s := testServer(t, reopened)
	defer s.CloseUpstreams()
	s.gateway.timeoutUnit = time.Millisecond
	// Occupy the sole connection. Neither operation may wait for SQLite or
	// quietly substitute default settings when the pool is busy.
	reopened.db.SetMaxOpenConns(1)
	conn, err := reopened.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	before := reopened.db.Stats().WaitCount
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if got := s.requestBodyTimeoutSeconds(ctx); got != 15 {
		t.Errorf("upload timeout = %d, want 15", got)
	}
	want := timeouts{11 * time.Millisecond, 12 * time.Millisecond, 13 * time.Millisecond, 14 * time.Millisecond}
	if got := s.gateway.routeTimeouts(ctx, Route{}); got != want {
		t.Errorf("upstream timeouts = %+v, want %+v", got, want)
	}
	if waits := reopened.db.Stats().WaitCount - before; waits != 0 {
		t.Errorf("unexpected database waits: %d", waits)
	}
}

func TestRuntimeTimeoutsSettingsAndImport(t *testing.T) {
	store := testStore(t)
	ctx := t.Context()
	g := &Gateway{store: store}
	check := func(want timeoutSettings) {
		t.Helper()
		if got := store.runtimeTimeouts(); got != want {
			t.Fatalf("runtime timeouts = %+v, want %+v", got, want)
		}
	}
	defaults := timeoutSettings{10, 120, 0, 300, 300}
	check(defaults)
	if err := store.PutSetting(ctx, "timeouts", map[string]int{"first_token": 31, "request_body": 40, "total": 1, "stream_total": 2}); err != nil {
		t.Fatal(err)
	}
	check(timeoutSettings{10, 31, 0, 300, 40})
	inflight, stop := g.requestTimeoutContext(ctx, time.Now())
	defer stop()
	doc := configDocument{Version: 1, Settings: settingsDocument{Timeouts: map[string]int{"first_token": 51, "request_body": 52}}}
	stale := mustImportRevision(t, store, doc)
	check(timeoutSettings{10, 31, 0, 300, 40})
	if err := store.updateSettings(ctx, settingsDocument{Timeouts: map[string]int{"stream_idle": 42, "max_duration": 43}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.applyConfigImport(ctx, stale, doc, nil, false); err == nil {
		t.Fatal("accepted stale preview")
	}
	check(timeoutSettings{10, 31, 43, 42, 40})
	if _, err := store.applyConfigImport(ctx, mustImportRevision(t, store, doc), doc, nil, false); err != nil {
		t.Fatal(err)
	}
	check(timeoutSettings{10, 51, 43, 42, 52})
	if got := g.routeTimeouts(inflight, Route{}); got != (timeouts{10 * time.Second, 31 * time.Second, 0, 300 * time.Second}) {
		t.Fatalf("settings changed during request: %+v", got)
	}
	if got := g.routeTimeouts(ctx, Route{}); got != (timeouts{10 * time.Second, 51 * time.Second, 43 * time.Second, 42 * time.Second}) {
		t.Fatalf("new request inherited stale settings: %+v", got)
	}
	// Direct writes can persist malformed data. Preserve the historical
	// fallback instead of retaining the last user's settings.
	if err := store.PutSetting(ctx, "timeouts", map[string]any{"request_body": 53, "connect": "bad"}); err != nil {
		t.Fatal(err)
	}
	check(defaults)
}

func TestRuntimeTimeoutsFailedCommit(t *testing.T) {
	store := testStore(t)
	ctx := t.Context()
	before := store.runtimeTimeouts()
	// Fail COMMIT itself after the new timeout row has been written and read.
	_, err := store.db.ExecContext(ctx, `
		CREATE TABLE timeout_parent(id INTEGER PRIMARY KEY);
		CREATE TABLE timeout_child(id INTEGER REFERENCES timeout_parent(id) DEFERRABLE INITIALLY DEFERRED);
		CREATE TRIGGER fail_timeout_commit AFTER UPDATE ON settings WHEN NEW.key='timeouts'
		BEGIN INSERT INTO timeout_child VALUES(1); END;`)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(ctx, "timeouts", map[string]int{"request_body": 123}); err == nil {
		t.Fatal("expected deferred constraint failure")
	}
	var persisted timeoutSettings
	if err := store.GetSetting(ctx, "timeouts", &persisted); err != nil || persisted != before || store.runtimeTimeouts() != before {
		t.Fatalf("failed commit changed timeouts: db=%+v runtime=%+v err=%v", persisted, store.runtimeTimeouts(), err)
	}
}

func TestRuntimeTimeoutsConcurrentWrites(t *testing.T) {
	store := testStore(t)
	ctx := t.Context()
	values := func(n int) map[string]int {
		return map[string]int{"connect": n, "failover_after": n, "max_duration": n, "stream_idle": n, "request_body": n}
	}
	if err := store.PutSetting(ctx, "timeouts", values(1)); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for writer := range 2 {
		wg.Go(func() {
			for i := range 40 {
				input := values(2 + 2*i + writer)
				var err error
				if writer == 0 {
					err = store.PutSetting(ctx, "timeouts", input)
				} else {
					err = store.updateSettings(ctx, settingsDocument{Timeouts: input})
				}
				if err != nil {
					t.Error(err)
					return
				}
				got := store.runtimeTimeouts()
				n := got.Connect
				if got != (timeoutSettings{n, n, n, n, n}) {
					t.Errorf("mixed timeout settings: %+v", got)
					return
				}
			}
		})
	}
	wg.Wait()
	var persisted timeoutSettings
	if err := store.GetSetting(ctx, "timeouts", &persisted); err != nil || persisted != store.runtimeTimeouts() {
		t.Fatalf("final db=%+v runtime=%+v err=%v", persisted, store.runtimeTimeouts(), err)
	}
}

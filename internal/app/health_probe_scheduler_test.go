package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func setProbeLimits(t *testing.T, s *Server, policy healthProbeSettings) {
	t.Helper()
	data, err := json.Marshal(policy)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.store.db.Exec(`INSERT INTO settings(key,value_json,updated_at) VALUES('health_probes',?,0) ON CONFLICT(key) DO UPDATE SET value_json=excluded.value_json`, string(data)); err != nil {
		t.Fatal(err)
	}
}

func probeOnce(t *testing.T, s *Server, now time.Time) {
	t.Helper()
	if err := s.runHealthProbe(t.Context(), now); err != nil {
		t.Fatal(err)
	}
}

func TestProbeBudgetIsSharedAndSurvivesRestart(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "GET" {
			t.Error("default policy must never perform inference")
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer up.Close()
	s, _, _ := seedProbeIntegration(t, up.URL, true)
	ctx := t.Context()
	opened := time.Date(2026, 1, 1, 22, 0, 0, 0, s.store.shanghai)
	probeIntegrationRefresh(t, s, opened, 1)
	setProbeLimits(t, s, healthProbeSettings{CatalogEnabled: true, DailyLimit: 2, IncidentLimit: 3})
	for _, step := range []struct {
		minutes int
		want    int32
	}{{0, 0}, {4, 0}, {5, 1}, {6, 1}, {19, 1}, {21, 2}, {85, 2}, {119, 2}} {
		probeOnce(t, s, opened.Add(time.Duration(step.minutes)*time.Minute))
		if calls.Load() != step.want {
			t.Fatalf("after %d min: %d calls", step.minutes, calls.Load())
		}
	}
	// No in-memory counter can enforce a restart-safe cap.
	reopened, err := OpenStore(s.store.Path())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reopened.Close() })
	restarted := testServer(t, reopened)
	probeOnce(t, restarted, opened.Add(120*time.Minute))
	for _, d := range []int{1, 2, 100} {
		probeOnce(t, restarted, opened.Add(time.Duration(d)*24*time.Hour))
	}
	if calls.Load() != 3 {
		t.Fatalf("lost the lifetime limit: %d", calls.Load())
	}
	for day, count := range map[string]int{"2026-01-01": 2, "2026-01-02": 1} {
		u, err := probeUsage(ctx, reopened.db, day)
		if err != nil || u.Attempts != count || u.Catalog != count || u.Text != 0 || u.UnknownCost != 0 || u.CostNano != 0 {
			t.Fatalf("%+v %v", u, err)
		}
	}
	plans, err := restarted.healthProbePlans(ctx, reopened.db, opened.Add(30*time.Hour))
	if err != nil || len(plans) != 1 || plans[0].Phase != "exhausted" || plans[0].NextAt != nil {
		t.Fatalf("plans %v, err %v", plans, err)
	}
}

func TestProbeCoalescesProviderAndSerializesDispatch(t *testing.T) {
	var calls atomic.Int32
	wait := make(chan struct{})
	started := make(chan struct{}, 8)
	release := sync.OnceFunc(func() { close(wait) })
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		started <- struct{}{}
		<-wait
		fmt.Fprint(w, `{"data":[{"id":"target"},{"id":"sibling"}]}`)
	}))
	defer up.Close()
	defer release()
	s, _, route := seedProbeIntegration(t, up.URL, true)
	if _, err := s.store.db.Exec("UPDATE routes SET enabled=1 WHERE id<>?", route.ID); err != nil {
		t.Fatal(err)
	}
	setProbeLimits(t, s, healthProbeSettings{CatalogEnabled: true, DailyLimit: 1, IncidentLimit: 2})
	now := time.Now().UTC()
	probeIntegrationRefresh(t, s, now, 2)
	now = now.Add(10 * time.Minute)
	ctx := t.Context()
	done := make(chan error, 1)
	go func() { done <- s.runHealthProbe(ctx, now) }()
	select {
	case <-started:
	case <-time.After(4 * time.Second):
		t.Fatal("no dispatch")
	}
	for range 5 {
		probeOnce(t, s, now)
	}
	usage, err := probeUsage(ctx, s.store.db, now.In(s.store.shanghai).Format(time.DateOnly))
	if err != nil || usage.Attempts != 1 || usage.Catalog != 1 {
		t.Fatalf("incorrect precharge: %+v %v", usage, err)
	}
	release()
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("unexpected calls %d", calls.Load())
	}
	probeIntegrationRefresh(t, s, now.Add(time.Minute), 0)
	var n int
	if err := s.store.db.QueryRow("SELECT count(*) FROM routes WHERE available=1").Scan(&n); err != nil || n != 2 {
		t.Fatalf("n=%d err=%v", n, err)
	}
}

func TestProbeSchedulePolicy(t *testing.T) {
	now := time.Now().UTC()
	on := healthProbeSettings{CatalogEnabled: true, TextEnabled: true, DailyLimit: 30, IncidentLimit: 8}
	timed := func(attempts int) probePlan {
		return probePlan{healthProbeInfo: healthProbeInfo{Attempts: attempts}, routeID: 4, problem: routeHealthAttemptFailure, mode: "text", openedAt: now.UnixMilli(), available: true}
	}
	for n, minutes := range []int{5, 15, 30, 60, 180, 180, 180, 180} {
		p := timed(n)
		p.plan(on, 0, now, nil)
		if p.NextAt == nil || p.NextAt.UnixMilli() != now.Add(time.Duration(minutes)*time.Minute).UnixMilli() {
			t.Errorf("invalid backoff %d", n)
		}
	}
	for _, mode := range []string{"rate_limit", "credentials", "other", ""} {
		p := timed(1)
		p.mode = mode
		p.Kind = "catalog"
		p.Status = "ok"
		p.plan(on, 0, now, nil)
		if p.NextAt != nil || p.NextKind != "" {
			t.Fatalf("dispatched a paid check for %s", mode)
		}
	}
	p := timed(1)
	p.retryMS = now.Add(6 * time.Hour).UnixMilli()
	p.plan(on, 0, now, map[int64]routeCooldownState{4: {Until: now.Add(35 * time.Minute)}})
	if p.Phase != "cooldown" || p.NextAt.UnixMilli() != p.retryMS {
		t.Fatal("lost longer retry-after")
	}
	off := on
	off.CatalogEnabled = false
	off.TextEnabled = false
	p = timed(0)
	p.plan(off, 0, now, nil)
	if p.NextAt != nil || p.Phase != "disabled" {
		t.Fatal("both checks are off")
	}
}

func TestProbeReservedAttemptCountsEvenOnInterruption(t *testing.T) {
	ctx := t.Context()
	s, _, _ := seedProbeIntegration(t, "https://no-network.invalid", true)
	now := time.Now()
	probeIntegrationRefresh(t, s, now, 1)
	setProbeLimits(t, s, healthProbeSettings{CatalogEnabled: true, DailyLimit: 30, IncidentLimit: 1})
	job, err := s.reserveProbes(ctx, now.Add(time.Hour))
	if err != nil || len(job.jobs) != 1 {
		t.Fatalf("reserve: %+v", err)
	}
	next, err := s.reserveProbes(ctx, now.Add(48*time.Hour))
	if err != nil || len(next.jobs) != 0 {
		t.Fatal("interrupted reservation was replayed")
	}
}

func TestHealthProbeConsentCheckedAtDispatch(t *testing.T) {
	for _, change := range []string{"policy", "catalog first", "ack", "provider", "capability", "new issue"} {
		t.Run(change, func(t *testing.T) {
			ctx := t.Context()
			s, provider, route := seedProbeIntegration(t, "https://before.invalid", false)
			key := probeIntegrationKey(t, s, 7)
			now := time.Now().UTC()
			incident := openProbeChatIncident(t, s, key, route, now.Add(-time.Hour), true)
			policy := healthProbeSettings{TextEnabled: true, DailyLimit: 2, IncidentLimit: 3}
			setProbeLimits(t, s, policy)
			batch, err := s.reserveProbes(ctx, now)
			if err != nil || len(batch.jobs) != 1 || batch.jobs[0].plan.NextKind != "text" {
				t.Fatalf("not reserved: %v", err)
			}
			switch change {
			case "policy":
				policy.TextEnabled = false
				setProbeLimits(t, s, policy)
			case "catalog first":
				policy.CatalogEnabled = true
				policy.IncidentLimit = 1
				setProbeLimits(t, s, policy)
			case "ack":
				err = s.store.acknowledgeHealth(ctx, healthAcknowledgement{"route", incident.ID, incident.AckToken}, now)
			case "provider":
				_, err = s.store.db.Exec("UPDATE providers SET base_url='https://after.invalid' WHERE id=?", provider.ID)
			case "capability":
				_, err = s.store.db.Exec("UPDATE routes SET cap_output_text_override='unsupported' WHERE id=?", route.ID)
			case "new issue":
				finishProbeChatFailure(t, s, key, route, now, 402, true)
			}
			if err != nil {
				t.Fatal(err)
			}
			if allowed, err := s.authorizeProbe(ctx, batch, func() time.Time { return now }); err != nil || allowed {
				t.Fatalf("stale check allowed=%t err=%v", allowed, err)
			}
			u, err := probeUsage(ctx, s.store.db, now.In(s.store.shanghai).Format(time.DateOnly))
			if err != nil || u.Attempts != 0 {
				t.Fatalf("unused reservation charged: %+v err=%v", u, err)
			}
			if change == "catalog first" {
				next, err := s.reserveProbes(ctx, now)
				if err != nil || len(next.jobs) != 1 || next.jobs[0].plan.NextKind != probeCatalogKind {
					t.Fatalf("updated policy did not reserve the catalog: %v", err)
				}
			}
		})
	}
}

func TestHealthProbeRestartEvidence(t *testing.T) {
	for _, change := range []string{"restart", "legacy completion", "capability changed"} {
		t.Run(change, func(t *testing.T) {
			ctx := t.Context()
			s, _, route := seedProbeIntegration(t, "https://server.invalid", false)
			key := probeIntegrationKey(t, s, 7)
			now := time.Now().UTC()
			openProbeChatIncident(t, s, key, route, now.Add(-time.Hour), true)
			setProbeLimits(t, s, healthProbeSettings{TextEnabled: true, DailyLimit: 20, IncidentLimit: 2})
			for i := range 2 {
				tick := now.Add(time.Duration(i) * time.Hour)
				batch, err := s.reserveProbes(ctx, tick)
				if err != nil || len(batch.jobs) != 1 {
					t.Fatalf("no reservation: %v", err)
				}
				if err = s.finishProbes(ctx, batch, tick, healthProbeResult{Status: "ok"}, nil); err != nil {
					t.Fatal(err)
				}
			}
			var pending int
			if err := s.store.db.QueryRow("SELECT count(*) FROM health_probe_gap").Scan(&pending); err != nil || pending != 0 {
				t.Fatal("modern requests left a gap")
			}
			switch change {
			case "legacy completion":
				// Older gateways use the same UPDATE but write no probe generation.
				if _, err := s.store.db.Exec("UPDATE request_logs SET attempts_json=attempts_json WHERE id=(SELECT id FROM request_logs LIMIT 1)"); err != nil {
					t.Fatal(err)
				}
			case "capability changed":
				if _, err := s.store.db.Exec("UPDATE routes SET cap_output_text_override='unsupported' WHERE id=?", route.ID); err != nil {
					t.Fatal(err)
				}
			}
			db, err := OpenStore(s.store.Path())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if err := db.refreshRouteHealth(ctx, now.Add(3*time.Hour)); err != nil {
				t.Fatal(err)
			}
			alerts := activeHealth(t, db, now.Add(3*time.Hour)).Alerts
			want := 0
			if change != "restart" {
				want = 1
			}
			if len(alerts) != want {
				t.Fatalf("wanted %d open, got %d", want, len(alerts))
			}
			var count int
			if err = db.db.QueryRow("SELECT count(*) FROM health_probe_runs").Scan(&count); err != nil || count != 2 {
				t.Fatal("lost probe budget")
			}
		})
	}
}

func TestHealthProbeUpgradeDoesNotAuthorizeUnknownIncident(t *testing.T) {
	for _, reopen := range []bool{false, true} {
		ctx := t.Context()
		s, _, route := seedProbeIntegration(t, "https://legacy.invalid", false)
		key := probeIntegrationKey(t, s, 7)
		now := time.Now()
		openProbeChatIncident(t, s, key, route, now.Add(-time.Hour), false)
		if _, err := s.store.db.Exec("DELETE FROM health_probe_evidence"); err != nil {
			t.Fatal(err)
		}
		if reopen {
			db, err := OpenStore(s.store.Path())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { db.Close() })
			s = testServer(t, db)
		}
		setProbeLimits(t, s, healthProbeSettings{TextEnabled: true, DailyLimit: 30, IncidentLimit: 8})
		finishProbeChatFailure(t, s, key, route, now, 503, true)
		plans, err := s.healthProbePlans(ctx, s.store.db, now.Add(time.Hour))
		if err != nil || len(plans) != 1 || plans[0].NextKind != "" || plans[0].NextAt != nil {
			t.Fatalf("paid legacy probe: %+v %v", plans, err)
		}
	}
}

func TestHealthProbeInFlightAuthFailureBlocksPaidProbe(t *testing.T) {
	for _, status := range []int{401, 402, 403} {
		ctx := t.Context()
		s, _, route := seedProbeIntegration(t, "https://switch.invalid", false)
		now := time.Now()
		openProbeChatIncident(t, s, probeIntegrationKey(t, s, 6), route, now.Add(-time.Hour), true)
		p := healthProbeSettings{CatalogEnabled: true, TextEnabled: true, DailyLimit: 30, IncidentLimit: 8}
		setProbeLimits(t, s, p)
		b, err := s.reserveProbes(ctx, now)
		if err != nil || len(b.jobs) != 1 || b.jobs[0].plan.NextKind != probeCatalogKind {
			t.Fatalf("missing catalog reservation: %v", err)
		}
		p.CatalogEnabled = false
		setProbeLimits(t, s, p)
		if err := s.finishProbes(ctx, b, now, healthProbeResult{Status: "http_error", HTTPStatus: status}, nil); err != nil {
			t.Fatal(err)
		}
		next, err := s.reserveProbes(ctx, now.Add(4*time.Hour))
		if err != nil || len(next.jobs) != 0 {
			t.Fatalf("auth failure %d allowed a paid retry: %v", status, err)
		}
	}
}

func TestProbeFirstUpgradeProtectsUnobservedFailure(t *testing.T) {
	ctx := t.Context()
	s, _, route := seedProbeIntegration(t, "https://old.invalid", false)
	now := time.Now()
	key := probeIntegrationKey(t, s, 9)
	finishProbeChatFailure(t, s, key, route, now.Add(-12*time.Minute), 503, false)
	// Simulate a database before the first upgrade: no evidence or candidate.
	if _, err := s.store.db.Exec("DELETE FROM health_probe_evidence"); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStore(s.store.Path())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reopened.Close() })
	current := testServer(t, reopened)
	at := now.Add(-7 * time.Minute)
	for i := range 5 {
		finishProbeChatFailure(t, current, key, route, at.Add(time.Duration(i)*time.Second), 503, true)
	}
	probeIntegrationRefresh(t, current, at.Add(5*time.Second), 0)
	finishProbeChatFailure(t, current, key, route, at.Add(6*time.Second), 503, true)
	incident := probeIntegrationRefresh(t, current, at.Add(7*time.Second), 1)[0]
	if incident.Failures != 7 {
		t.Fatalf("expected the pre-upgrade failure plus six new requests, got %d", incident.Failures)
	}
	setProbeLimits(t, current, healthProbeSettings{TextEnabled: true, DailyLimit: 30, IncidentLimit: 8})
	batch, err := current.reserveProbes(ctx, now.Add(time.Hour))
	if err != nil || len(batch.jobs) != 0 {
		t.Fatalf("a mixed pre-upgrade sample authorized dispatch: %v", err)
	}
}

func TestProbeMidnightBeforeAndDuringAuthorization(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		ctx := t.Context()
		s, _, _ := seedProbeIntegration(t, "https://quota.invalid", true)
		midnight := time.Date(2026, 11, 1, 0, 0, 0, 0, s.store.shanghai)
		probeIntegrationRefresh(t, s, midnight.Add(-time.Hour), 1)
		setProbeLimits(t, s, healthProbeSettings{CatalogEnabled: true, DailyLimit: 1, IncidentLimit: 8})
		batch, err := s.reserveProbes(ctx, midnight.Add(-time.Millisecond))
		if err != nil || len(batch.jobs) != 1 {
			t.Fatal("unexpected empty reservation", err)
		}
		clock := func() time.Time {
			if blocked {
				blocked = false
				return midnight.Add(-time.Millisecond)
			}
			return midnight
		}
		if ok, err := s.authorizeProbe(ctx, batch, clock); err != nil || ok {
			t.Fatalf("yesterday's budget spent after midnight: %v", err)
		}
		for _, day := range []string{"2026-10-31", "2026-11-01"} {
			usage, err := probeUsage(ctx, s.store.db, day)
			if err != nil || usage.Attempts != 0 {
				t.Fatalf("unexpected charge %+v %v", usage, err)
			}
		}
	}
}

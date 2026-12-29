package app

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestHealthProbeInFlightBackoff(t *testing.T) {
	for _, tc := range []struct {
		name   string
		code   int
		rotate bool
	}{
		{"acknowledged-429", 429, false},
		{"rotated-429", 429, true},
		{"rotated-401", 401, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			var calls atomic.Int32
			started, release := make(chan struct{}), make(chan struct{})
			resume := sync.OnceFunc(func() { close(release) })
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					close(started)
					<-release
					w.Header().Set("Retry-After", "3600")
					w.WriteHeader(tc.code)
					return
				}
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			defer up.Close()
			defer resume()
			s, provider, route := seedProbeIntegration(t, up.URL, true)
			now := time.Date(2026, 1, 2, 10, 0, 0, 0, s.store.shanghai)
			first := probeIntegrationRefresh(t, s, now.Add(-10*time.Minute), 1)[0]
			done := make(chan error, 1)
			go func() { done <- s.runHealthProbe(ctx, now) }()
			select {
			case <-started:
			case err := <-done:
				t.Fatalf("probe ended before dispatch: %v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("probe did not reach the catalog")
			}
			var err error
			if tc.rotate {
				_, err = s.store.UpdateProvider(ctx, provider.ID, ProviderInput{
					Name: provider.Name, Protocol: provider.Protocol, BaseURL: provider.BaseURL, APIKey: "synthetic-replacement",
				})
			} else {
				err = s.store.acknowledgeHealth(ctx, healthAcknowledgement{"route", first.ID, first.AckToken}, now)
			}
			resume()
			if probeErr := <-done; err != nil || probeErr != nil {
				t.Fatalf("edit: %v, probe: %v", err, probeErr)
			}
			if tc.rotate {
				// The old attempt counts, but its HTTP error cannot block a
				// check with the new credential after the normal backoff.
				probeOnce(t, s, now.Add(16*time.Minute))
			} else {
				// The new incident missed the original batch but shares its provider.
				if _, err := s.store.db.Exec("UPDATE routes SET enabled=1 WHERE id<>?", route.ID); err != nil {
					t.Fatal(err)
				}
				if next := probeIntegrationRefresh(t, s, now.Add(time.Minute), 1)[0]; next.RouteID == route.ID {
					t.Fatal("expected a newly opened sibling incident")
				}
				probeOnce(t, s, now.Add(59*time.Minute))
				if calls.Load() != 1 {
					t.Fatal("acknowledgement discarded the provider's Retry-After")
				}
				probeOnce(t, s, now.Add(61*time.Minute))
			}
			if calls.Load() != 2 {
				t.Fatalf("expected one eligible retry, got %d total calls", calls.Load())
			}
		})
	}
}

func unavailableProbeCatalog(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(up.Close)
	return up.URL, &calls
}

func TestHealthProbeBatchChargeSurvivesIncidentDeletion(t *testing.T) {
	url, calls := unavailableProbeCatalog(t)
	s, _, _ := seedProbeIntegration(t, url, true)
	if _, err := s.store.db.Exec("UPDATE routes SET enabled=1"); err != nil {
		t.Fatal(err)
	}
	setProbeLimits(t, s, healthProbeSettings{CatalogEnabled: true, DailyLimit: 1, IncidentLimit: 8})
	now := time.Date(2026, 1, 2, 10, 0, 0, 0, s.store.shanghai)
	probeIntegrationRefresh(t, s, now.Add(-10*time.Minute), 2)
	probeOnce(t, s, now)
	var total, charged int
	if err := s.store.db.QueryRow("SELECT COUNT(*),SUM(charged) FROM health_probe_runs").Scan(&total, &charged); err != nil || total != 2 || charged != 1 {
		t.Fatalf("batch rows=%d charges=%d: %v", total, charged, err)
	}
	if _, err := s.store.db.Exec("DELETE FROM route_health_incidents WHERE id IN (SELECT incident_id FROM health_probe_runs WHERE charged=1)"); err != nil {
		t.Fatal(err)
	}
	probeOnce(t, s, now.Add(30*time.Minute))
	usage, err := probeUsage(t.Context(), s.store.db, now.Format(time.DateOnly))
	if err != nil || usage.Attempts != 1 || usage.Catalog != 1 || calls.Load() != 1 {
		t.Fatalf("deleting the charged incident released daily quota: calls=%d usage=%+v err=%v", calls.Load(), usage, err)
	}
}

func TestHealthProbeMinuteSharedAcrossProviders(t *testing.T) {
	firstURL, first := unavailableProbeCatalog(t)
	secondURL, second := unavailableProbeCatalog(t)
	s, _, route := seedProbeIntegration(t, firstURL, true)
	other, err := s.store.CreateProvider(t.Context(), ProviderInput{
		Name: "other", Protocol: ProtocolOpenAI, BaseURL: secondURL, APIKey: contractCredential,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Move the fixture's missing sibling to a separate catalog before opening either incident.
	if _, err := s.store.db.Exec(`UPDATE provider_models SET provider_id=? WHERE id IN
		(SELECT provider_model_id FROM routes WHERE id<>?); UPDATE routes SET enabled=1`, other.ID, route.ID); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 2, 10, 0, 0, 0, s.store.shanghai)
	probeIntegrationRefresh(t, s, now.Add(-10*time.Minute), 2)
	reopened, err := OpenStore(s.store.Path())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reopened.Close() })
	another := testServer(t, reopened)
	probeOnce(t, s, now)
	probeOnce(t, another, now.Add(30*time.Second))
	if first.Load()+second.Load() != 1 {
		t.Fatalf("same-minute dispatches: %d, %d", first.Load(), second.Load())
	}
	probeOnce(t, another, now.Add(61*time.Second))
	if first.Load() != 1 || second.Load() != 1 {
		t.Fatalf("next minute did not serve the other provider: %d, %d", first.Load(), second.Load())
	}
}

func TestHealthProbeCannotDispatchAnOldReservation(t *testing.T) {
	for _, scenario := range []string{"expired", "newer", "backoff", "replay"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			s, provider, _ := seedProbeIntegration(t, "https://reserved.invalid", true)
			now := time.Now()
			probeIntegrationRefresh(t, s, now.Add(-time.Hour), 1)
			job, err := s.reserveProbes(ctx, now)
			if err != nil || len(job.jobs) != 1 {
				t.Fatalf("failed to reserve: %v", err)
			}
			clock := func() time.Time { return now }
			switch scenario {
			case "expired":
				now = now.Add(31 * time.Second)
			case "newer":
				another := testServer(t, s.store)
				now = now.Add(16 * time.Minute)
				newer, err := another.reserveProbes(ctx, now)
				if err != nil || len(newer.jobs) != 1 {
					t.Fatalf("second allocation: %v", err)
				}
				if err := another.finishProbes(ctx, newer, now, healthProbeResult{HTTPStatus: 429, RetryAfter: time.Hour, Status: "http_error"}, nil); err != nil {
					t.Fatal(err)
				}
			case "backoff":
				if _, err := s.store.db.Exec("INSERT INTO health_probe_backoff VALUES(?,0,?)", provider.ID, now.Add(time.Hour).UnixMilli()); err != nil {
					t.Fatal(err)
				}
			case "replay":
				if authorized, err := s.authorizeProbe(ctx, job, clock); err != nil || !authorized {
					t.Fatalf("initial authorization failed %v", err)
				}
			}
			if ok, err := s.authorizeProbe(ctx, job, clock); err != nil || ok {
				t.Fatalf("unexpected dispatch: %v", err)
			}
			if scenario == "replay" {
				var n int
				if err := s.store.db.QueryRow("SELECT COUNT(*) FROM health_probe_runs WHERE dispatched=1").Scan(&n); err != nil || n != 1 {
					t.Fatal("replay refunded a dispatched job")
				}
			}
		})
	}
}

func TestHealthProbeAuthBlocksOtherRoutesUntilCredentialChange(t *testing.T) {
	ctx := t.Context()
	s, p, target := seedProbeIntegration(t, "https://auth.invalid", true)
	now := time.Now()
	first := probeIntegrationRefresh(t, s, now.Add(-time.Hour), 1)[0]
	b, err := s.reserveProbes(ctx, now)
	if err != nil || len(b.jobs) != 1 {
		t.Fatalf("missing reservation: %v", err)
	}
	if err := s.finishProbes(ctx, b, now, healthProbeResult{Status: "http_error", HTTPStatus: 401}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.store.acknowledgeHealth(ctx, healthAcknowledgement{"route", first.ID, first.AckToken}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.db.Exec("UPDATE routes SET enabled=1 WHERE id<>?", target.ID); err != nil {
		t.Fatal(err)
	}
	second := probeIntegrationRefresh(t, s, now.Add(time.Minute), 1)[0]
	if second.RouteID == target.ID {
		t.Fatal("missing sibling")
	}
	check := func(want string) {
		plans, err := s.healthProbePlans(ctx, s.store.db, now.Add(time.Hour))
		if err != nil || len(plans) != 1 || plans[0].Phase != want {
			t.Fatalf("wanted %s, got %+v %v", want, plans, err)
		}
	}
	check("manual")
	if _, err := s.store.db.Exec("UPDATE providers SET api_key='synthetic-new' WHERE id=?", p.ID); err != nil {
		t.Fatal(err)
	}
	check("scheduled")
}

func TestHealthRefreshPreservesIncidentHistoryAndActiveBudget(t *testing.T) {
	ctx := t.Context()
	s, provider, r := seedProbeIntegration(t, "https://fixture.invalid", false)
	now := time.Now().UTC().Truncate(time.Second)
	old := now.AddDate(0, 0, -45)
	insert := func(id int, closed any) {
		t.Helper()
		_, err := s.store.db.ExecContext(ctx, `INSERT INTO route_health_incidents
 (id,route_id,provider_name,upstream_model,kind,opened_at,closed_at,missing_streak,attempts,failures,timeouts,fallback_hidden_failures)
 VALUES(?,?,?,?,'attempt_failure',?,?,0,8,6,0,0)`, id, r.ID, provider.Name, r.UpstreamModel, old.UnixMilli(), closed)
		if err != nil {
			t.Fatal(err)
		}
	}
	insert(1, old.Add(time.Hour).UnixMilli()) // Pre-upgrade history, no probe.
	insert(2, old.Add(time.Hour).UnixMilli())
	insert(3, nil)
	cutoff := now.Add(-30 * 24 * time.Hour)
	insert(4, cutoff.UnixMilli())
	insert(5, cutoff.Add(time.Hour).UnixMilli())
	logProbe := func(id any, at time.Time) {
		t.Helper()
		_, err := s.store.db.ExecContext(ctx, `INSERT INTO health_probe_runs
 (incident_id,started_at,day,kind,status,provider_id,generation) VALUES(?,?,?,'catalog','missing',?,0)`,
			id, at.UnixMilli(), at.Format(time.DateOnly), provider.ID)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []any{2, 3, 4, 5, nil} {
		logProbe(id, old)
	}
	logProbe(nil, cutoff)
	logProbe(nil, now)
	if err := s.store.refreshRouteHealth(ctx, now); err != nil {
		t.Fatal(err)
	}
	report, err := s.store.routeHealthReport(ctx, now, false)
	if err != nil || len(report.Alerts) != 5 {
		t.Fatalf("lost incident history: count=%d err=%v", len(report.Alerts), err)
	}
	if alerts := activeHealth(t, s.store, now).Alerts; len(alerts) != 1 || alerts[0].ID != 3 {
		t.Fatal("closed incidents must stay out of active alerts")
	}
	var total, protected, recent int
	err = s.store.db.QueryRowContext(ctx, `SELECT COUNT(*),COUNT(DISTINCT incident_id) FILTER (WHERE incident_id IN (3,4,5)),
 COUNT(*) FILTER (WHERE incident_id IS NULL AND started_at>=?) FROM health_probe_runs`, cutoff.UnixMilli()).Scan(&total, &protected, &recent)
	if err != nil || total != 5 || protected != 3 || recent != 2 {
		t.Fatalf("probe retention: total=%d protected=%d recent=%d err=%v", total, protected, recent, err)
	}
}

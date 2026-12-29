package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The target and a disabled sibling share one catalog. A third model has
// no route. Neither of those other models may change on a positive probe.
func seedProbeIntegration(t *testing.T, baseURL string, missing bool) (*Server, Provider, Route) {
	t.Helper()
	ctx := t.Context()
	store := testStore(t)
	s := testServer(t, store)
	p, err := store.CreateProvider(ctx, ProviderInput{
		Name: "probe-provider", Protocol: ProtocolOpenAI, BaseURL: baseURL, APIKey: contractCredential,
	})
	if err != nil {
		t.Fatal(err)
	}
	syncModels := func(names ...string) {
		t.Helper()
		result := DiscoveryResult{Authoritative: true, HTTPStatus: 200}
		for _, name := range names {
			result.Models = append(result.Models, DiscoveredModel{ID: name, Metadata: json.RawMessage(`{"origin":"sync"}`)})
		}
		if err := store.ApplyDiscovery(ctx, p, result, "manual", time.Now(), nil); err != nil {
			t.Fatal(err)
		}
	}
	syncModels("target", "sibling", "unchanged")
	models, err := store.ListProviderModels(ctx, p.ID)
	if err != nil || len(models) != 3 {
		t.Fatalf("initial catalog: %d models, err=%v", len(models), err)
	}
	var target Route
	for _, model := range models {
		if model.UpstreamModel == "unchanged" {
			continue
		}
		enabled := model.UpstreamModel == "target"
		route, err := store.CreateRoute(ctx, RouteInput{
			ProviderModelID: model.ID, Alias: "alias-" + model.UpstreamModel, Enabled: enabled, PublicVisible: enabled,
			CostType: "paid", InputPriceNano: int64ptr(1_000_000), OutputPriceNano: int64ptr(2_000_000),
			Capabilities: Capabilities{Chat: CapabilitySupported, InputText: CapabilitySupported, OutputText: CapabilitySupported},
		})
		if err != nil {
			t.Fatal(err)
		}
		if enabled {
			target = route
		}
	}
	if missing {
		for range 3 {
			syncModels("unchanged")
		}
	}
	p, err = store.Provider(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	return s, p, target
}

func probeIntegrationRefresh(t *testing.T, s *Server, now time.Time, want int) []routeHealthAlert {
	t.Helper()
	if err := s.store.refreshRouteHealth(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	alerts := activeHealth(t, s.store, now).Alerts
	if len(alerts) != want {
		t.Fatalf("got %d active incidents, want %d", len(alerts), want)
	}
	return alerts
}

func TestHealthProbeIntegrationCatalog(t *testing.T) {
	for _, scenario := range []string{"hit", "not-listed", "acknowledged-in-flight", "credential-changed-in-flight"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			var calls atomic.Int32
			started := make(chan struct{})
			release := make(chan struct{})
			resume := sync.OnceFunc(func() { close(release) })
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) != 1 || r.Method != http.MethodGet || r.RequestURI != "/models" {
					t.Error("unexpected dispatch for a missing catalog model")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				checkProbeAuthentication(t, r, ProtocolOpenAI)
				close(started)
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
				name := "target"
				if scenario == "not-listed" {
					name = "target-other"
				}
				fmt.Fprintf(w, `{"data":[{"id":%q,"origin":"probe"},{"id":"sibling"},{"id":"new-model"}],"has_more":true}`, name)
			}))
			defer upstream.Close()
			defer resume()
			s, p, route := seedProbeIntegration(t, upstream.URL, true)
			now := time.Now().UTC().Add(-5 * time.Hour)
			first := probeIntegrationRefresh(t, s, now, 1)[0]
			if first.Kind != routeHealthCatalogMissing || first.RouteID != route.ID || first.MissingStreak != 3 {
				t.Fatal("catalog setup did not open the expected incident")
			}
			before, err := s.store.ListProviderModels(ctx, p.ID)
			if err != nil {
				t.Fatal(err)
			}
			now = now.Add(4 * time.Hour)
			done := make(chan error, 1)
			go func() { done <- s.runHealthProbe(ctx, now) }()
			select {
			case <-started:
			case err := <-done:
				t.Fatalf("no catalog request dispatched, err=%v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("catalog dispatch did not start")
			}
			// Changes commit after dispatch but before a matching answer arrives.
			switch scenario {
			case "acknowledged-in-flight":
				err = s.store.acknowledgeHealth(ctx, healthAcknowledgement{"route", first.ID, first.AckToken}, now.Add(time.Second))
			case "credential-changed-in-flight":
				_, err = s.store.UpdateProvider(ctx, p.ID, ProviderInput{
					Name: p.Name, Protocol: p.Protocol, BaseURL: p.BaseURL, APIKey: "synthetic-rotated-value",
				})
			}
			resume()
			if probeErr := <-done; err != nil || probeErr != nil {
				t.Fatalf("concurrent change err=%v, probe err=%v", err, probeErr)
			}
			want := 1
			if scenario == "hit" || scenario == "acknowledged-in-flight" {
				want = 0
			}
			probeIntegrationRefresh(t, s, now.Add(time.Minute), want)
			after, err := s.store.ListProviderModels(ctx, p.ID)
			if err != nil || len(after) != len(before) {
				t.Fatalf("probe imported catalog items, err=%v", err)
			}
			for i, model := range after {
				if model.ID != route.ProviderModelID || scenario != "hit" {
					if !reflect.DeepEqual(model, before[i]) {
						t.Error("probe changed a model without current positive evidence for it")
					}
					continue
				}
				if model.MissingStreak != 0 || model.Route == nil || !model.Route.Available || !model.Route.Enabled ||
					!bytes.Equal(model.Metadata, before[i].Metadata) {
					t.Error("probe failed to restore only availability and the missing counter")
				}
			}
			history, err := s.store.routeHealth(ctx, now.Add(time.Minute))
			if err != nil || len(history.Alerts) != 1 || history.Alerts[0].ID != first.ID ||
				(history.Alerts[0].RecoveredAt != nil) != (scenario == "hit") {
				t.Fatal("stale or missing evidence was treated as recovery, or a valid recovery was lost")
			}
			if want == 0 {
				if err := s.runHealthProbe(ctx, now.Add(4*time.Hour)); err != nil {
					t.Fatal(err)
				}
			}
			var runs int
			if err := s.store.db.QueryRowContext(ctx, `SELECT count(*) FROM model_sync_runs`).Scan(&runs); err != nil {
				t.Fatal(err)
			}
			current, err := s.store.Provider(ctx, p.ID)
			if err != nil || runs != 4 || calls.Load() != 1 || !reflect.DeepEqual(p.LastSyncAt, current.LastSyncAt) ||
				!reflect.DeepEqual(p.NextSyncAt, current.NextSyncAt) || current.LastSyncError != p.LastSyncError {
				t.Fatal("catalog probe changed sync history, advanced the schedule or probed an inactive incident")
			}
		})
	}
}

const probeIntegrationToken = "sk-gw-synthetic-integration-key"

func probeIntegrationKey(t *testing.T, s *Server, limit int) DownstreamKey {
	t.Helper()
	key, err := s.store.CreateKey(t.Context(), KeyInput{
		Name: "probe-user", Enabled: boolp(true), PermissionMode: "all", RPMLimit: &limit, DailyLimit: &limit,
	}, probeIntegrationToken)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func finishProbeChatFailure(t *testing.T, s *Server, key DownstreamKey, route Route, at time.Time, status int, textEligible bool) {
	t.Helper()
	finishProbeFailure(t, s, key, route, at, status, &requestTelemetry{
		endpoint: "/v1/chat/completions", deliveryMode: "nonstream", textProbeEligible: textEligible, probeRoutes: []Route{route},
	})
}

func finishProbeFailure(t *testing.T, s *Server, key DownstreamKey, route Route, at time.Time, status int, telemetry *requestTelemetry) {
	t.Helper()
	ctx := t.Context()
	id := fmt.Sprintf("failed-chat-%d", at.UnixMilli())
	if err := s.store.ReserveRequest(ctx, key, route.Alias, id, at); err != nil {
		t.Fatal(err)
	}
	defer s.store.EndRequest(id)
	attempt := AttemptLog{Ordinal: 1, RouteID: route.ID, RouteAlias: route.Alias, ProviderID: route.ProviderID, ProviderName: route.ProviderName,
		Status: "failed", HTTPStatus: status, DurationMS: 50, Diagnostics: &AttemptDiagnostics{ErrorSource: "upstream", ErrorStage: "headers"}}
	if err := s.store.FinishRequest(ctx, RequestRecord{
		ID: id, KeyID: key.ID, KeyName: key.Name, ClientModel: route.Alias, StartedAt: at, HTTPStatus: status,
		DurationMS: 50, Attempts: []AttemptLog{attempt}, Usage: Usage{Quality: "unknown"},
		Telemetry: telemetry,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestHealthProbeIntegrationUncertainEvidence(t *testing.T) {
	// No incident is open here. An unrelated old failure should expire after a
	// quiet window, but neither a missing snapshot nor an unrelated API can
	// provide proof of a plain Chat failure.
	up := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("recording evidence dispatched a probe")
	}))
	defer up.Close()
	s, _, route := seedProbeIntegration(t, up.URL, false)
	key := probeIntegrationKey(t, s, 8)
	base := &requestTelemetry{endpoint: "/v1/chat/completions", deliveryMode: "nonstream", textProbeEligible: true, probeRoutes: []Route{route}}
	noSnapshot, native, stream := *base, *base, *base
	noSnapshot.probeRoutes = nil
	native.endpoint = "/v1/responses"
	stream.deliveryMode = "native_stream"
	at := time.Now().UTC()
	quiet := routeHealthWindow + time.Minute
	for i, tc := range []struct {
		delay     time.Duration
		telemetry *requestTelemetry
		want      string
	}{
		{quiet, nil, "other"},
		{quiet, &noSnapshot, "other"},
		{quiet, &native, "other"},
		{quiet, base, "text"},
		{time.Second, &stream, "other"},
		{quiet, &stream, "stream"},
		{time.Second, base, "other"},
	} {
		at = at.Add(tc.delay)
		finishProbeFailure(t, s, key, route, at, 503, tc.telemetry)
		var mode string
		var generation int
		if err := s.store.db.QueryRowContext(t.Context(), `SELECT mode,generation FROM health_probe_evidence WHERE route_id=?`,
			route.ID).Scan(&mode, &generation); err != nil {
			t.Fatal(err)
		}
		if mode != tc.want || generation != i+1 {
			t.Fatalf("failure %d: mode=%s generation=%d", i+1, mode, generation)
		}
	}
}

func openProbeChatIncident(t *testing.T, s *Server, key DownstreamKey, route Route, at time.Time, textEligible bool) routeHealthAlert {
	t.Helper()
	for i, status := range []int{503, 504, 503, 504, 503} {
		finishProbeChatFailure(t, s, key, route, at.Add(time.Duration(i-6)*time.Second), status, textEligible)
	}
	probeIntegrationRefresh(t, s, at.Add(-time.Second), 0)
	finishProbeChatFailure(t, s, key, route, at.Add(-500*time.Millisecond), 504, textEligible)
	first := probeIntegrationRefresh(t, s, at, 1)[0]
	if first.Kind != routeHealthAttemptFailure || first.RouteID != route.ID || first.Failures != 6 || first.Timeouts != 3 {
		t.Fatal("request samples did not produce the expected attempt failure")
	}
	return first
}

func TestHealthProbeIntegrationText(t *testing.T) {
	ctx := t.Context()
	var catalogs, texts atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkProbeAuthentication(t, r, ProtocolOpenAI)
		switch {
		case r.Method == http.MethodGet && r.RequestURI == "/models":
			catalogs.Add(1)
			io.WriteString(w, `{"data":[{"id":"target"}]}`)
		case r.Method == http.MethodPost && r.RequestURI == "/chat/completions":
			texts.Add(1)
			var in struct {
				Model  string `json:"model"`
				Stream bool   `json:"stream"`
				Limit  int    `json:"max_tokens"`
			}
			if json.NewDecoder(r.Body).Decode(&in) != nil || in.Model != "target" || in.Stream || in.Limit != 8 {
				t.Error("text verification did not target the failed nonstream Chat route")
			}
			// A valid stop without usage must not be priced from estimated counts.
			io.WriteString(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"private-reply"},"finish_reason":"stop"}]}`)
		default:
			t.Error("unexpected probe endpoint or method")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer upstream.Close()
	s, _, route := seedProbeIntegration(t, upstream.URL, false)
	store := s.store
	memorySettingsSession(t, s)
	key := probeIntegrationKey(t, s, 6)
	now := time.Now().UTC().Add(-13 * time.Hour).Truncate(time.Second)
	first := openProbeChatIncident(t, s, key, route, now, true)
	query := UsageQuery{From: now.Add(-time.Hour), To: now.Add(24 * time.Hour), Bucket: "day", Group: "key", Metric: "requests"}
	before, err := store.UsageAnalytics(ctx, query)
	if err != nil || before["totals"].(map[string]any)["requests"] != int64(6) {
		t.Fatalf("expected six real requests before probing, err=%v", err)
	}
	keyBefore, err := store.Key(ctx, key.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Two earlier failures still need just one more to start a real cooldown.
	// A synthetic success must neither start that cooldown nor reset the count.
	s.gateway.cooldowns.failure(route.ID, 503, "")
	s.gateway.cooldowns.failure(route.ID, 503, "")
	for step := 0; step < 3; step++ {
		now = now.Add(4 * time.Hour)
		if step == 1 {
			setProbeLimits(t, s, healthProbeSettings{CatalogEnabled: true, TextEnabled: true, DailyLimit: 30, IncidentLimit: 8})
		}
		if err := s.runHealthProbe(ctx, now); err != nil {
			t.Fatal(err)
		}
		if catalogs.Load() != 1 || texts.Load() != int32(step) {
			t.Fatalf("step %d dispatched %d catalog and %d text calls", step, catalogs.Load(), texts.Load())
		}
		if step < 2 {
			if got := probeIntegrationRefresh(t, s, now.Add(time.Minute), 1)[0]; got.ID != first.ID {
				t.Fatal("catalog or a single text success replaced the original incident")
			}
		}
	}
	probeIntegrationRefresh(t, s, now.Add(time.Minute), 0)
	history, err := store.routeHealth(ctx, now.Add(time.Minute))
	if err != nil || len(history.Alerts) != 1 || history.Alerts[0].ID != first.ID || history.Alerts[0].RecoveredAt == nil {
		t.Fatal("two successful text probes did not recover the original incident")
	}
	if _, cooling := s.gateway.cooldowns.active(route.ID); cooling {
		t.Fatal("automatic probe started a business cooldown")
	}
	s.gateway.cooldowns.failure(route.ID, 503, "")
	if _, cooling := s.gateway.cooldowns.active(route.ID); !cooling {
		t.Fatal("automatic probe reset the business failure counter")
	}
	after, err := store.UsageAnalytics(ctx, query)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("probe changed business usage statistics")
	}
	keyAfter, err := store.Key(ctx, key.ID)
	if err != nil || !reflect.DeepEqual(keyBefore, keyAfter) {
		t.Fatal("probe used the downstream key")
	}
	var logs, userLogs, charged, telemetry, contents int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*),COUNT(downstream_key_id),COUNT(cost_nano),
(SELECT COUNT(*) FROM request_telemetry),(SELECT COUNT(*) FROM request_contents) FROM request_logs`).
		Scan(&logs, &userLogs, &charged, &telemetry, &contents); err != nil {
		t.Fatal(err)
	}
	if logs != 6 || userLogs != 6 || charged != 0 || telemetry != 6 || contents != 0 {
		t.Error("probe affected request logs, quota, billing, telemetry or saved content")
	}
	w := memoryAdminCall(s, "/admin/api/route-health/probes", "")
	var summary struct {
		Day         string `json:"day"`
		Attempts    int    `json:"attempts"`
		Catalog     int    `json:"catalog"`
		Text        int    `json:"text"`
		Tokens      int64  `json:"tokens"`
		CostNano    int64  `json:"cost_nano"`
		UnknownCost int    `json:"unknown_cost"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &summary) != nil || summary.Day == "" ||
		summary.Attempts != summary.Catalog+summary.Text || summary.UnknownCost != summary.Text ||
		summary.Tokens != 0 || summary.CostNano != 0 {
		t.Fatalf("invalid probe-only usage summary, HTTP %d", w.Code)
	}
	for _, private := range []string{contractCredential, probeIntegrationToken, "private-reply", "Reply only OK.", upstream.URL} {
		if strings.Contains(w.Body.String(), private) {
			t.Error("probe summary exposed request or response details")
		}
	}
}

// Send through authentication, resolution, the adapter, transport, and
// FinishRequest. The edit runs while the original upstream still has the
// request, not before resolution or after the failure has been recorded.
func TestHealthProbeIntegrationPublicFailure(t *testing.T) {
	for _, tc := range []struct {
		name, extra, want string
	}{
		{"plain", "", "text"},
		{"stream", `,"stream":true`, "stream"},
		{"tool", `,"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}]`, "other"},
		{"unknown-extension", `,"vendor_tool":{"type":"search"}`, "other"},
		{"credential-changed", "", "other"},
		{"endpoint-changed", `,"stream":true`, "other"},
		{"model-changed", "", "other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			started, release := make(chan struct{}), make(chan struct{})
			resume := sync.OnceFunc(func() { close(release) })
			var calls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					checkProbeAuthentication(t, r, ProtocolOpenAI)
					close(started)
					<-release
				}
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			defer up.Close()
			defer resume()
			s, provider, route := seedProbeIntegration(t, up.URL, false)
			probeIntegrationKey(t, s, 1)
			body := []byte(`{"model":"alias-target","messages":[{"role":"user","content":"fixture-message"}]` + tc.extra + `}`)
			done := make(chan int, 1)
			go func() {
				done <- request(s.Handler(), http.MethodPost, "/v1/chat/completions", s.cfg.APIHost, probeIntegrationToken, body).Code
			}()
			select {
			case <-started:
			case code := <-done:
				t.Fatalf("public request never reached the fixture: HTTP %d", code)
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for public dispatch")
			}
			switch tc.name {
			case "credential-changed", "endpoint-changed":
				in := ProviderInput{Name: provider.Name, Protocol: provider.Protocol, BaseURL: provider.BaseURL}
				if tc.name == "credential-changed" {
					in.APIKey = "synthetic-rotated-value"
				} else {
					in.BaseURL += "/replacement"
				}
				if _, err := s.store.UpdateProvider(ctx, provider.ID, in); err != nil {
					t.Fatal(err)
				}
			case "model-changed":
				update := route.configInput()
				if err := s.store.db.QueryRowContext(ctx, `SELECT id FROM provider_models WHERE provider_id=? AND upstream_model='unchanged'`,
					provider.ID).Scan(&update.ProviderModelID); err != nil {
					t.Fatal(err)
				}
				if _, err := s.store.UpdateRoute(ctx, route.ID, update); err != nil {
					t.Fatal(err)
				}
			}
			resume()
			if status := <-done; status != http.StatusServiceUnavailable || calls.Load() != 1 {
				t.Fatalf("unexpected public response: HTTP %d calls=%d", status, calls.Load())
			}
			var mode, attempts, failure string
			var generation int
			if err := s.store.db.QueryRowContext(ctx, `SELECT e.mode,e.generation,l.attempts_json,l.final_error
FROM health_probe_evidence e JOIN request_logs l ON l.actual_route_id=e.route_id WHERE e.route_id=?`,
				route.ID).Scan(&mode, &generation, &attempts, &failure); err != nil {
				t.Fatal(err)
			}
			if generation != 1 || mode != tc.want {
				t.Fatalf("unexpected evidence: generation %d mode %s", generation, mode)
			}
			for _, private := range []string{contractCredential, probeIntegrationToken, up.URL, "fixture-message"} {
				if strings.Contains(attempts+failure, private) {
					t.Fatal("resolution snapshot or request content leaked into diagnostics")
				}
			}
		})
	}
}

func TestHealthProbeIntegrationMixedFailures(t *testing.T) {
	for _, tc := range []struct {
		name, want  string
		firstStatus int
		firstText   bool
	}{
		{"non-text", "other", 503, false},
		{"auth", "credentials", 401, true},
		{"billing", "credentials", 402, true},
		{"rate-limit", "rate_limit", 429, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			defer up.Close()
			s, _, route := seedProbeIntegration(t, up.URL, false)
			key := probeIntegrationKey(t, s, 8)
			setProbeLimits(t, s, healthProbeSettings{TextEnabled: true, DailyLimit: 30, IncidentLimit: 8})
			now := time.Now().UTC().Truncate(time.Second)
			finishProbeChatFailure(t, s, key, route, now.Add(-10*time.Minute), tc.firstStatus, tc.firstText)
			for i := range 5 {
				finishProbeChatFailure(t, s, key, route, now.Add(time.Duration(i-6)*time.Second), 503, true)
			}
			probeIntegrationRefresh(t, s, now.Add(-time.Second), 0)
			finishProbeChatFailure(t, s, key, route, now.Add(-500*time.Millisecond), 503, true)
			first := probeIntegrationRefresh(t, s, now, 1)[0]
			probeOnce(t, s, now.Add(time.Hour))
			// The entire original rolling sample has expired. The incident has
			// not recovered. Another plain failure must not lift the restriction.
			finishProbeChatFailure(t, s, key, route, now.Add(2*time.Hour), 503, true)
			probeOnce(t, s, now.Add(3*time.Hour))
			var mode string
			var generation int
			if err := s.store.db.QueryRowContext(t.Context(), `SELECT mode,generation FROM health_probe_evidence WHERE route_id=?`,
				route.ID).Scan(&mode, &generation); err != nil {
				t.Fatal(err)
			}
			if mode != tc.want || generation != 8 || calls.Load() != 0 {
				t.Fatalf("mixed failures: mode=%s generation=%d calls=%d", mode, generation, calls.Load())
			}
			if got := probeIntegrationRefresh(t, s, now.Add(3*time.Hour), 1)[0]; got.ID != first.ID {
				t.Fatal("mixed incident was replaced")
			}
		})
	}
}

func TestHealthProbeIntegrationEvidence(t *testing.T) {
	for _, tc := range []struct {
		name        string
		initialText bool
		laterStatus int
		laterText   bool
		wantCalls   int32
	}{
		{"non-text-chat", false, 0, false, 0},
		{"payment-required", true, http.StatusPaymentRequired, true, 1},
		{"changed-to-non-text", true, http.StatusServiceUnavailable, false, 1},
		{"text-output-disabled", true, 0, false, 1},
		{"credential-rotated", true, 0, false, 1},
		{"new-failure-between-successes", true, http.StatusServiceUnavailable, true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != http.MethodPost || r.RequestURI != "/chat/completions" {
					t.Error("unexpected endpoint with catalog probes disabled")
				}
				io.WriteString(w, adapterFixtures[ProtocolOpenAI].noUsage)
			}))
			defer upstream.Close()
			s, provider, route := seedProbeIntegration(t, upstream.URL, false)
			key := probeIntegrationKey(t, s, 7)
			opened := time.Now().UTC().Add(-13 * time.Hour).Truncate(time.Second)
			first := openProbeChatIncident(t, s, key, route, opened, tc.initialText)
			policy := healthProbeSettings{TextEnabled: true, DailyLimit: 30, IncidentLimit: 2}
			setProbeLimits(t, s, policy)
			one := opened.Add(4 * time.Hour)
			probeOnce(t, s, one)
			if got := calls.Load(); got != int32(boolInt(tc.initialText)) {
				t.Fatalf("unexpected initial text dispatch count %d", got)
			}
			probeIntegrationRefresh(t, s, one.Add(time.Minute), 1)
			switch tc.name {
			case "text-output-disabled":
				update := route.configInput()
				update.ProviderModelID = route.ProviderModelID
				update.CapabilityOverrides.OutputText = stringPointer(CapabilityUnsupported)
				if _, err := s.store.UpdateRoute(t.Context(), route.ID, update); err != nil {
					t.Fatal(err)
				}
			case "credential-rotated":
				if _, err := s.store.UpdateProvider(t.Context(), provider.ID, ProviderInput{
					Name: provider.Name, Protocol: provider.Protocol, BaseURL: provider.BaseURL, APIKey: "synthetic-rotated-value",
				}); err != nil {
					t.Fatal(err)
				}
			default:
				if tc.laterStatus != 0 {
					finishProbeChatFailure(t, s, key, route, one.Add(2*time.Minute), tc.laterStatus, tc.laterText)
				}
			}
			// No health pass observes that new failure within the rolling window.
			// Only the completion recorded by FinishRequest can invalidate the
			// earlier success or block the next call for a billing or media error.
			two := one.Add(4 * time.Hour)
			probeIntegrationRefresh(t, s, two.Add(-time.Minute), 1)
			probeOnce(t, s, two)
			if calls.Load() != tc.wantCalls {
				t.Fatalf("got %d text calls, want %d", calls.Load(), tc.wantCalls)
			}
			if got := probeIntegrationRefresh(t, s, two.Add(time.Minute), 1)[0]; got.ID != first.ID {
				t.Fatal("a new business failure was masked by earlier probe results")
			}
			// The per-incident budget must hold even on a fresh accounting day.
			// Ineligible checks must not create reservations either.
			probeOnce(t, s, two.Add(24*time.Hour))
			var runs int32
			if err := s.store.db.QueryRowContext(t.Context(), `SELECT count(*) FROM health_probe_runs WHERE incident_id=?`,
				first.ID).Scan(&runs); err != nil {
				t.Fatal(err)
			}
			if calls.Load() != tc.wantCalls || runs != tc.wantCalls {
				t.Fatalf("unexpected extra dispatch or reservation: calls=%d runs=%d", calls.Load(), runs)
			}
			if tc.wantCalls == 2 {
				// The second successful call was the first *after* the new
				// failure. One more authorized success can now prove recovery.
				policy.IncidentLimit++
				setProbeLimits(t, s, policy)
				three := two.Add(28 * time.Hour)
				probeOnce(t, s, three)
				if calls.Load() != 3 {
					t.Fatal("an increased incident limit did not allow a fresh confirmation")
				}
				probeIntegrationRefresh(t, s, three.Add(time.Minute), 0)
			}
		})
	}
}

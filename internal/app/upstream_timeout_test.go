package app

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func runTimeoutTestRequest(t *testing.T, g *Gateway, ctx context.Context, stream bool, routes ...Route) ([]AttemptLog, error) {
	t.Helper()
	req := idleTestRequest(t)
	req.Stream = stream
	putJSON(req.Raw, "stream", stream)
	if stream {
		_, _, _, _, attempts, err := g.ExecuteStream(ctx, httptest.NewRecorder(), req, routes)
		return attempts, err
	}
	_, attempts, err := g.ExecuteNonStream(ctx, req, routes)
	return attempts, err
}

func TestLastRouteCanOutwaitLegacyLimits(t *testing.T) {
	g := idleTestGateway(t, 0)
	if err := g.store.PutSetting(context.Background(), "timeouts", map[string]int{
		"connect": 500, "first_token": 10, "total": 15, "stream_total": 20,
	}); err != nil {
		t.Fatal(err)
	}
	route := diagnosticRoute("https://fixture.invalid/v1")
	client := g.httpClient(500 * time.Millisecond)
	if tr := client.Transport.(*http.Transport); tr.ResponseHeaderTimeout != 0 {
		t.Fatal("transport has a header deadline")
	}
	for _, stream := range []bool{false, true} {
		client.Transport = nativeResponsesRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			if !idleFixtureWait(r.Context(), 45*time.Millisecond) {
				return nil, r.Context().Err()
			}
			body := `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`
			if stream {
				body = "data: " + idleTextChunk + "\n\ndata: [DONE]\n\n"
			}
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		attempts, err := runTimeoutTestRequest(t, g, context.Background(), stream, route)
		if err != nil || len(attempts) != 1 || attempts[0].Status != "success" {
			t.Fatalf("stream=%t attempts=%+v err=%v", stream, attempts, err)
		}
	}
}

func TestRequestAndRouteDeadlinesUseEarliestBound(t *testing.T) {
	for _, tc := range []struct {
		name                string
		stream              bool
		global, route, want int
	}{
		{"nonstream-global", false, 65, 0, 65},
		{"stream-global", true, 65, 0, 65},
		{"route-only", false, 0, 60, 60},
		{"shorter-route", true, 400, 60, 60},
		{"shorter-global", false, 60, 400, 60},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := idleTestGateway(t, tc.global)
			g.httpClient(500 * time.Millisecond).Transport = nativeResponsesRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				if !idleFixtureWait(r.Context(), time.Second) {
					return nil, r.Context().Err()
				}
				return nil, errors.New("missing deadline")
			})
			route := diagnosticRoute("https://fixture.invalid/v1")
			route.ID = 1
			if tc.route != 0 {
				route.TotalTimeoutSec = &tc.route
			}
			logs, err := runTimeoutTestRequest(t, g, context.Background(), tc.stream, route)
			var api *APIError
			if !errors.As(err, &api) || api.Status != 504 || api.Code != "upstream_timeout" || api.Timeout == nil ||
				api.Attempts != 1 || api.Timeout.FailedOver || api.Timeout.TimeoutStage != "max_duration" || api.Timeout.BudgetMS != int64(tc.want) {
				t.Fatalf("error=%+v logs=%+v", api, logs)
			}
			if len(logs) != 1 || logs[0].Diagnostics.ErrorCode != "upstream_max_duration_timeout" || g.cooldowns.entries[route.ID] != nil {
				t.Fatalf("logs=%+v cooldowns=%v", logs, g.cooldowns.entries)
			}
		})
	}
}

func TestRequestDeadlineSpansFailoverAttempts(t *testing.T) {
	g := idleTestGateway(t, 240)
	var remaining time.Duration
	g.httpClient(500 * time.Millisecond).Transport = nativeResponsesRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "second.invalid" {
			deadline, ok := r.Context().Deadline()
			if !ok {
				return nil, errors.New("second dispatch has no deadline")
			}
			remaining = time.Until(deadline)
		}
		if !idleFixtureWait(r.Context(), time.Second) {
			return nil, r.Context().Err()
		}
		return nil, errors.New("missing deadline")
	})
	first, second := diagnosticRoute("https://first.invalid/v1"), diagnosticRoute("https://second.invalid/v1")
	first.ID, second.ID = 1, 2
	logs, err := runTimeoutTestRequest(t, g, context.Background(), false, first, second)
	var api *APIError
	if !errors.As(err, &api) || api.Timeout == nil || api.Code != "upstream_timeout" || api.Attempts != 2 ||
		!api.Timeout.FailedOver || api.Timeout.TimeoutStage != "max_duration" || api.Timeout.BudgetMS != 240 {
		t.Fatalf("error=%+v logs=%+v", api, logs)
	}
	if len(logs) != 2 || logs[0].Diagnostics.TimeoutBudgetMS != 70 || logs[0].Diagnostics.ErrorCode != "upstream_failover_timeout" ||
		logs[1].Diagnostics.ErrorCode != "upstream_max_duration_timeout" || remaining <= 0 || remaining > 175*time.Millisecond {
		t.Fatalf("second remaining=%s logs=%+v", remaining, logs)
	}
	if g.cooldowns.entries[1] == nil || len(g.cooldowns.entries[1].failures) != 1 || g.cooldowns.entries[2] != nil {
		t.Fatalf("cooldowns=%v", g.cooldowns.entries)
	}
}

func TestDownstreamCancelReachesUpstreamWithoutCooldown(t *testing.T) {
	g := idleTestGateway(t, 0)
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	var sawCancel bool
	g.httpClient(500 * time.Millisecond).Transport = nativeResponsesRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		cancel()
		select {
		case <-r.Context().Done():
			sawCancel = true
		case <-time.After(250 * time.Millisecond):
			return nil, errors.New("upstream did not receive cancellation")
		}
		return nil, r.Context().Err()
	})
	route := diagnosticRoute("https://fixture.invalid/v1")
	route.ID = 1
	logs, err := runTimeoutTestRequest(t, g, parent, true, route)
	if !sawCancel || safeClientError(err) != "downstream_closed" || len(logs) != 1 || g.cooldowns.entries[route.ID] != nil {
		t.Fatalf("upstream canceled=%t error=%v logs=%+v cooldowns=%v", sawCancel, err, logs, g.cooldowns.entries)
	}
}

func TestNonStreamFailoverReadingBodyThenRouteDeadline(t *testing.T) {
	g := idleTestGateway(t, 0)
	first, second := diagnosticRoute("https://first.invalid/v1"), diagnosticRoute("https://second.invalid/v1")
	first.ID, second.ID = 1, 2
	failover, limit := 45, 75
	first.FirstTokenTimeoutSec, second.TotalTimeoutSec = &failover, &limit
	g.httpClient(500 * time.Millisecond).Transport = nativeResponsesRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "first.invalid" {
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: &nativeResponsesBlockingBody{closed: make(chan struct{})}}, nil
		}
		if !idleFixtureWait(r.Context(), time.Second) {
			return nil, r.Context().Err()
		}
		return nil, errors.New("missing route limit")
	})
	safety, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	logs, err := runTimeoutTestRequest(t, g, safety, false, first, second)
	var api *APIError
	if !errors.As(err, &api) || api.Code != "all_routes_failed" || api.LastFailure == nil ||
		api.LastFailure.TimeoutStage != "max_duration" || api.LastFailure.BudgetMS != 75 || !api.LastFailure.FailedOver {
		t.Fatalf("error=%+v logs=%+v", api, logs)
	}
	if len(logs) != 2 || logs[0].Diagnostics.ErrorCode != "upstream_failover_timeout" || logs[0].Diagnostics.TimeoutBudgetMS != 45 ||
		g.cooldowns.entries[1] == nil || g.cooldowns.entries[2] != nil {
		t.Fatalf("logs=%+v cooldowns=%v", logs, g.cooldowns.entries)
	}
}

func TestMultimodalReplayInheritsRequestDeadline(t *testing.T) {
	g := idleTestGateway(t, 200)
	route := nativeMultimodalRoute("https://fixture.invalid/v1")
	route.TotalTimeoutSec = nil
	var deadlines []time.Time
	g.httpClient(500 * time.Millisecond).Transport = nativeResponsesRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		deadline, ok := r.Context().Deadline()
		if !ok {
			return nil, errors.New("missing request deadline")
		}
		deadlines = append(deadlines, deadline)
		if len(deadlines) == 1 {
			return nil, io.ErrUnexpectedEOF
		}
		if !idleFixtureWait(r.Context(), time.Second) {
			return nil, r.Context().Err()
		}
		return nil, errors.New("replay exceeded deadline")
	})
	_, _, _, _, logs, err := g.ExecuteStream(context.Background(), httptest.NewRecorder(), nativeMultimodalRequest(t, "image"), []Route{route})
	var api *APIError
	if len(deadlines) != 2 || !deadlines[0].Equal(deadlines[1]) || !errors.As(err, &api) || api.Code != "upstream_timeout" ||
		api.Attempts != 2 || api.Timeout == nil || api.Timeout.TimeoutStage != "max_duration" {
		t.Fatalf("deadlines=%v error=%+v logs=%+v", deadlines, api, logs)
	}
}

func TestReasoningFallbackRetainsOriginalDeadline(t *testing.T) {
	g := idleTestGateway(t, 220)
	route := diagnosticRoute("https://fixture.invalid/v1")
	req := auditRequest(t, `{"model":"m","reasoning_effort":"high","messages":[{"role":"user","content":"hi"}]}`)
	var deadlines []time.Time
	g.httpClient(500 * time.Millisecond).Transport = nativeResponsesRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		deadline, ok := r.Context().Deadline()
		if !ok {
			return nil, errors.New("missing request deadline")
		}
		deadlines = append(deadlines, deadline)
		if len(deadlines) == 1 {
			// Only the rejection makes another candidate eligible. The original
			// dispatch must outlive failover_after while no candidate is queued.
			if !idleFixtureWait(r.Context(), 90*time.Millisecond) {
				return nil, r.Context().Err()
			}
			response := nativeResponsesTestResponse(`{"error":{"message":"reasoning_effort is unsupported"}}`, false)
			response.StatusCode = 400
			return response, nil
		}
		if !idleFixtureWait(r.Context(), time.Second) {
			return nil, r.Context().Err()
		}
		return nil, errors.New("fallback exceeded deadline")
	})
	_, logs, err := g.ExecuteNonStream(context.Background(), req, []Route{route})
	var api *APIError
	if len(logs) != 2 || len(deadlines) != 2 || !deadlines[0].Equal(deadlines[1]) || logs[1].Reasoning.Fallback == nil ||
		!errors.As(err, &api) || api.Attempts != 2 || api.Timeout == nil || api.Timeout.TimeoutStage != "max_duration" {
		t.Fatalf("deadlines=%v error=%+v logs=%+v", deadlines, api, logs)
	}
}

package app

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
)

func TestNearestReasoningEffortRoundsUpAndClamps(t *testing.T) {
	listed := func(values ...string) *[]string { return &values }
	for _, tc := range []struct {
		listed    *[]string
		requested string
		want      string
		ok        bool
	}{
		{listed("high", "low", "medium"), "none", "low", true},
		{listed("high", "low", "medium"), "minimal", "low", true},
		{listed("high", "low", "medium"), "medium", "medium", true},
		{listed("high", "low", "medium"), "xhigh", "high", true},
		{listed("high", "low", "medium"), "max", "high", true},
		{listed("low", "high"), "medium", "high", true},
		{listed("high", "max"), "low", "high", true},
		{listed("high", "low", "max", "none"), "medium", "high", true},
		{listed("high", "low", "max", "none"), "xhigh", "max", true},
		{listed("adaptive"), "low", "", false},
		{listed(), "low", "", false},
		{nil, "low", "", false},
		{listed("low", "high"), "adaptive", "", false},
	} {
		got, ok := nearestReasoningEffort(tc.listed, tc.requested)
		if got != tc.want || ok != tc.ok {
			t.Errorf("listed=%v requested=%q: got %q,%t want %q,%t", tc.listed, tc.requested, got, ok, tc.want, tc.ok)
		}
	}
}

// Upstream records each received effort and optionally rejects the first one
// as an unsupported reasoning control.
func effortRecordingUpstream(t *testing.T, stream, rejectFirst bool) (*httptest.Server, func() []any) {
	t.Helper()
	var mu sync.Mutex
	var seen []any
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		controls, err := readReasoningParameters(r.Body)
		if err != nil {
			t.Error(err)
		}
		mu.Lock()
		seen = append(seen, controls["reasoning_effort"])
		first := len(seen) == 1
		mu.Unlock()
		if rejectFirst && first {
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"error":{"message":"reasoning_effort value is not supported"}}`)
			return
		}
		reasoningFlowReply(w, stream)
	}))
	t.Cleanup(up.Close)
	return up, func() []any {
		mu.Lock()
		defer mu.Unlock()
		return append([]any(nil), seen...)
	}
}

func TestReasoningUnlistedEffortUsesNearestLevelThenRouteMap(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, force := range []bool{false, true} {
			t.Run(fmt.Sprintf("stream=%t/force=%t", stream, force), func(t *testing.T) {
				up, seen := effortRecordingUpstream(t, stream, false)
				server := testServer(t, testStore(t))
				t.Cleanup(server.CloseUpstreams)
				req := auditRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"minimal"}`)
				req.Stream = stream
				if force {
					req, _ = applyKeyReasoningPolicy(req, KeyReasoningPolicy{Default: KeyReasoningRule{Mode: "force", Effort: "minimal"}})
				}
				route := fallbackTestRoute(up.URL)
				route.SupportedReasoningEfforts = &[]string{"high", "low"}
				route.ReasoningEffortMap = map[string]string{"low": "medium"}
				attempts, _, err := executeFallbackTest(server.gateway, req, route)
				if err != nil || len(attempts) != 1 || attempts[0].Status != "success" {
					t.Fatalf("attempts=%+v error=%v", attempts, err)
				}
				if got := seen(); !reflect.DeepEqual(got, []any{"medium"}) {
					t.Fatalf("upstream efforts=%v want [medium]", got)
				}
				audit := attempts[0].Reasoning
				if audit.InputEffort != "minimal" || audit.RouteEffort != "low" || audit.RouteEffortRule != "nearest" || audit.MappedEffort != "medium" || audit.Fallback != nil {
					t.Fatalf("nearest audit=%+v fallback=%+v", audit, audit.Fallback)
				}
				if req.ReasoningEffort != "minimal" {
					t.Fatal("nearest plan mutated the original request")
				}
			})
		}
	}
}

func TestReasoningExplicitMapAcceptsUnlistedEffort(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint(stream), func(t *testing.T) {
			up, seen := effortRecordingUpstream(t, stream, false)
			server := testServer(t, testStore(t))
			t.Cleanup(server.CloseUpstreams)
			req := auditRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"xhigh"}`)
			req.Stream = stream
			route := fallbackTestRoute(up.URL)
			route.SupportedReasoningEfforts = &[]string{"high", "low"}
			route.ReasoningEffortMap = map[string]string{"xhigh": "high"}
			attempts, _, err := executeFallbackTest(server.gateway, req, route)
			if err != nil || len(attempts) != 1 || attempts[0].Reasoning.Fallback != nil || attempts[0].Reasoning.RouteEffort != "xhigh" || attempts[0].Reasoning.RouteEffortRule != "" || attempts[0].Reasoning.MappedEffort != "high" {
				t.Fatalf("attempts=%+v error=%v", attempts, err)
			}
			if got := seen(); !reflect.DeepEqual(got, []any{"high"}) {
				t.Fatalf("upstream efforts=%v want [high]", got)
			}
		})
	}
}

func TestReasoningNearestLevelRejectedUpstreamFallsBackToDefault(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint(stream), func(t *testing.T) {
			up, seen := effortRecordingUpstream(t, stream, true)
			server := testServer(t, testStore(t))
			t.Cleanup(server.CloseUpstreams)
			req := auditRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"max"}`)
			req.Stream = stream
			route := fallbackTestRoute(up.URL)
			route.SupportedReasoningEfforts = &[]string{"high", "low"}
			attempts, _, err := executeFallbackTest(server.gateway, req, route)
			if err != nil || len(attempts) != 2 || attempts[1].Status != "success" {
				t.Fatalf("attempts=%+v error=%v", attempts, err)
			}
			if got := seen(); !reflect.DeepEqual(got, []any{"high", nil}) {
				t.Fatalf("upstream efforts=%v want [high <nil>]", got)
			}
			if a := attempts[0].Reasoning; a.RouteEffort != "high" || a.RouteEffortRule != "nearest" || a.Fallback != nil {
				t.Fatalf("nearest attempt audit=%+v", a)
			}
			if a := attempts[1].Reasoning; a.RouteEffort != "" || a.RouteEffortRule != "" {
				t.Fatalf("default fallback kept a route effort: %+v", a)
			}
			if f := attempts[1].Reasoning.Fallback; f == nil || f.ReasonCode != "upstream_reasoning_rejected" || f.RequestedEffort != "max" || f.EffectiveEffort != "" {
				t.Fatalf("default fallback audit=%+v", f)
			}
		})
	}
}

func TestReasoningRoutePlanOrderPrefersListedThenNearestThenDefault(t *testing.T) {
	req := auditRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"minimal"}`)
	nearest := fallbackTestRoute("http://127.0.0.1:1")
	nearest.ID, nearest.SupportedReasoningEfforts = 1, &[]string{"low"}
	none := fallbackTestRoute("http://127.0.0.1:1")
	none.ID, none.SupportedReasoningEfforts = 2, &[]string{}
	exact := fallbackTestRoute("http://127.0.0.1:1")
	exact.ID, exact.SupportedReasoningEfforts = 3, &[]string{"minimal"}
	plans := initialRouteAttempts([]Route{nearest, none, exact}, req)
	var order []int64
	for _, plan := range plans {
		order = append(order, plan.route.ID)
	}
	if !reflect.DeepEqual(order, []int64{3, 1, 2}) {
		t.Fatalf("plan order=%v want [3 1 2]", order)
	}
	if plans[1].request.ReasoningEffort != "low" || plans[2].request.ReasoningEffort != "" || plans[2].fallback.ReasonCode != "model_effort_unsupported" {
		t.Fatalf("plans=%+v", plans)
	}
}

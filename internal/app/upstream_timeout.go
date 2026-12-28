package app

import (
	"context"
	"errors"
	"io"
	"time"
)

type timeouts struct{ Connect, FailoverAfter, MaxDuration, StreamIdle time.Duration }

type timeoutWindow struct {
	start  time.Time
	budget time.Duration
}

type upstreamTimeoutKey struct{}
type upstreamTimeoutState struct {
	settings timeouts
	maximum  timeoutWindow
	connect  timeoutWindow
}

func (g *Gateway) timeoutDuration(seconds int) time.Duration {
	unit := g.timeoutUnit
	if unit == 0 {
		unit = time.Second
	}
	return time.Duration(seconds) * unit
}

func (g *Gateway) routeTimeouts(ctx context.Context, route Route) timeouts {
	var to timeouts
	if state, ok := ctx.Value(upstreamTimeoutKey{}).(*upstreamTimeoutState); ok {
		to = state.settings
	} else {
		v := g.store.runtimeTimeouts()
		to = timeouts{g.timeoutDuration(v.Connect), g.timeoutDuration(v.FailoverAfter), g.timeoutDuration(v.MaxDuration), g.timeoutDuration(v.StreamIdle)}
	}
	if route.ConnectTimeoutSec != nil {
		to.Connect = g.timeoutDuration(*route.ConnectTimeoutSec)
	}
	if route.FirstTokenTimeoutSec != nil {
		to.FailoverAfter = g.timeoutDuration(*route.FirstTokenTimeoutSec)
	}
	if route.TotalTimeoutSec != nil {
		to.MaxDuration = g.timeoutDuration(*route.TotalTimeoutSec)
	}
	return to
}

// A synthesized multimodal replay inherits the original settings and deadline.
func (g *Gateway) requestTimeoutContext(ctx context.Context, started time.Time) (context.Context, context.CancelFunc) {
	if ctx.Value(upstreamTimeoutKey{}) != nil {
		return ctx, func() {}
	}
	to := g.routeTimeouts(ctx, Route{})
	state := &upstreamTimeoutState{settings: to, maximum: timeoutWindow{started, to.MaxDuration}}
	ctx = context.WithValue(ctx, upstreamTimeoutKey{}, state)
	if to.MaxDuration > 0 {
		return context.WithDeadlineCause(ctx, started.Add(to.MaxDuration), errUpstreamMaxDurationTimeout)
	}
	return ctx, func() {}
}

func attemptTimeoutContext(ctx context.Context, started time.Time, to timeouts, route Route) (context.Context, context.CancelFunc) {
	state := *ctx.Value(upstreamTimeoutKey{}).(*upstreamTimeoutState)
	state.connect = timeoutWindow{started, to.Connect}
	deadline := started.Add(to.MaxDuration)
	parentDeadline, limited := ctx.Deadline()
	if route.TotalTimeoutSec != nil && to.MaxDuration > 0 && (!limited || deadline.Before(parentDeadline)) {
		state.maximum = timeoutWindow{started, to.MaxDuration}
		return context.WithDeadlineCause(context.WithValue(ctx, upstreamTimeoutKey{}, &state), deadline, errUpstreamMaxDurationTimeout)
	}
	return context.WithCancel(context.WithValue(ctx, upstreamTimeoutKey{}, &state))
}

// A shorter (or equal) deadline already enforces the bound and owns its cause.
func failoverBudget(ctx context.Context, budget time.Duration, hasNext bool) time.Duration {
	if !hasNext {
		return 0
	}
	if deadline, limited := ctx.Deadline(); limited && !time.Now().Add(budget).Before(deadline) {
		return 0
	}
	return budget
}

type phaseTimeout struct {
	cause  error
	window timeoutWindow
}

func (e *phaseTimeout) Error() string { return e.cause.Error() }
func (e *phaseTimeout) Unwrap() error { return e.cause }

func recordTimeoutTiming(d *AttemptDiagnostics, ctx context.Context) {
	if ctx == nil || d.TimeoutStage == "" {
		return
	}
	var window timeoutWindow
	if state, ok := ctx.Value(upstreamTimeoutKey{}).(*upstreamTimeoutState); ok {
		switch d.TimeoutStage {
		case "max_duration":
			window = state.maximum
		case "connect":
			window = state.connect
		}
	}
	var phase *phaseTimeout
	if (d.TimeoutStage == "idle" || d.TimeoutStage == "failover") && errors.As(context.Cause(ctx), &phase) {
		window = phase.window
	}
	if !window.start.IsZero() {
		d.TimeoutBudgetMS = window.budget.Milliseconds()
		d.TimeoutWaitedMS = time.Since(window.start).Milliseconds()
	}
}

func finishUpstreamError(ctx context.Context, attempts []AttemptLog, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(context.Cause(ctx), errUpstreamMaxDurationTimeout) {
		d := &AttemptDiagnostics{TimeoutStage: "max_duration"}
		recordTimeoutTiming(d, ctx)
		return upstreamTimeoutError(d, dispatchedAttemptCount(attempts))
	}
	if ctx.Err() != nil {
		var api *APIError
		if errors.As(err, &api) {
			return classifyDiagnostic(ctx, nil, ctx.Err(), "prepare")
		}
		return err
	}
	for i := len(attempts) - 1; i >= 0; i-- {
		last := &attempts[i]
		if last.Reasoning == nil || last.Reasoning.DispatchState != "dispatch_attempted" {
			continue
		}
		if last.Diagnostics != nil && last.Diagnostics.TimeoutStage != "" {
			return terminalUpstreamError(attempts, last, "")
		}
		break
	}
	return err
}

func (g *Gateway) recordRouteFailure(ctx context.Context, a *AttemptLog, status int, retryAfter string) {
	if ctx.Err() == nil && a.Diagnostics.ErrorSource != "downstream" && a.Diagnostics.TimeoutStage != "max_duration" {
		g.cooldowns.failure(a.RouteID, status, retryAfter)
	}
}

// A custom transport may block in Read until Close even when its context is done.
// Join a running Close before the caller tears down the response.
func closeOnCancel(ctx context.Context, body io.Closer) func() {
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(done)
		_ = body.Close()
	})
	return func() {
		if !stop() {
			<-done
		}
	}
}

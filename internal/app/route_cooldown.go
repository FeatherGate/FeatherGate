package app

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Cooldown policy. A route that just told us to back off, rejected our
// credentials, or keeps failing is skipped for a short while instead of being
// called again by every request. State is in memory: a restart forgets it and
// the next request simply probes the route again.
const (
	cooldownRateLimitDefault = 60 * time.Second
	cooldownRateLimitMin     = 5 * time.Second
	cooldownRateLimitMax     = 5 * time.Minute
	cooldownAuth             = 5 * time.Minute
	cooldownErrors           = 30 * time.Second
	cooldownErrorWindow      = time.Minute
	cooldownErrorThreshold   = 3
)

const (
	cooldownReasonRateLimited = "rate_limited"
	cooldownReasonAuth        = "auth"
	cooldownReasonErrors      = "upstream_errors"
)

type routeCooldownState struct {
	Until  time.Time
	Reason string
}

type routeCooldownEntry struct {
	routeCooldownState
	failures []time.Time
}

// routeCooldowns is keyed by route ID. The zero value is ready to use.
type routeCooldowns struct {
	mu      sync.Mutex
	clock   func() time.Time // test seam; nil selects time.Now
	entries map[int64]*routeCooldownEntry
}

func (c *routeCooldowns) now() time.Time {
	if c.clock != nil {
		return c.clock()
	}
	return time.Now()
}

// active reports the cooldown that currently applies to a stored route.
func (c *routeCooldowns) active(routeID int64) (routeCooldownState, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.entries[routeID]
	if entry == nil || !entry.Until.After(c.now()) {
		return routeCooldownState{}, false
	}
	return entry.routeCooldownState, true
}

func (c *routeCooldowns) snapshot() map[int64]routeCooldownState {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	out := map[int64]routeCooldownState{}
	for id, entry := range c.entries {
		if entry.Until.After(now) {
			out[id] = entry.routeCooldownState
		}
	}
	return out
}

func (c *routeCooldowns) success(routeID int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, routeID)
}

// failure records one failed upstream call. status is the upstream HTTP status,
// or 0 when the call failed before a status arrived (connect, timeout, broken
// response). Client errors such as 400 or 404 say nothing about route health.
func (c *routeCooldowns) failure(routeID int64, status int, retryAfter string) {
	if routeID <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	entry := c.entries[routeID]
	if entry == nil {
		if c.entries == nil {
			c.entries = map[int64]*routeCooldownEntry{}
		}
		entry = &routeCooldownEntry{}
		c.entries[routeID] = entry
	}
	switch {
	case status == http.StatusTooManyRequests:
		entry.Until, entry.Reason = now.Add(rateLimitCooldown(retryAfter, now)), cooldownReasonRateLimited
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		entry.Until, entry.Reason = now.Add(cooldownAuth), cooldownReasonAuth
	case status == 0 || status >= 500:
		recent := entry.failures[:0]
		for _, at := range entry.failures {
			if now.Sub(at) < cooldownErrorWindow {
				recent = append(recent, at)
			}
		}
		entry.failures = append(recent, now)
		if len(entry.failures) >= cooldownErrorThreshold {
			entry.Until, entry.Reason, entry.failures = now.Add(cooldownErrors), cooldownReasonErrors, nil
		}
	}
}

func rateLimitCooldown(retryAfter string, now time.Time) time.Duration {
	wait := cooldownRateLimitDefault
	if safe := safeUpstreamRetryAfter(retryAfter, now); safe != "" {
		if seconds, err := strconv.Atoi(safe); err == nil {
			wait = time.Duration(seconds) * time.Second
		} else if when, err := http.ParseTime(safe); err == nil {
			wait = when.Sub(now)
		}
	}
	return min(max(wait, cooldownRateLimitMin), cooldownRateLimitMax)
}

// skipCoolingRoutes drops planned attempts whose route is cooling down. When
// that leaves nothing, the caller gets an immediate error carrying the
// shortest remaining wait instead of another doomed upstream call.
func (g *Gateway) skipCoolingRoutes(ctx context.Context, planned []routeAttempt) ([]routeAttempt, *APIError) {
	if isPlaygroundRun(ctx) {
		return planned, nil
	}
	usable := make([]routeAttempt, 0, len(planned))
	var soonest routeCooldownState
	for _, plan := range planned {
		state, cooling := g.cooldowns.active(plan.route.ID)
		if !cooling {
			usable = append(usable, plan)
		} else if soonest.Until.IsZero() || state.Until.Before(soonest.Until) {
			soonest = state
		}
	}
	if len(usable) > 0 || len(planned) == 0 {
		return usable, nil
	}
	status := http.StatusServiceUnavailable
	if soonest.Reason == cooldownReasonRateLimited {
		status = http.StatusTooManyRequests
	}
	wait := int(soonest.Until.Sub(g.cooldowns.now()).Seconds()) + 1
	return nil, &APIError{Status: status, Type: "upstream_error", Code: "upstream_cooldown", UpstreamStatus: status, RetryAfter: strconv.Itoa(wait),
		Message: "upstream routes are cooling down after " + strings.ReplaceAll(soonest.Reason, "_", " ") + "; retry after " + strconv.Itoa(wait) + " seconds"}
}

// isRequestRejection reports a 400/422: the upstream refused the request
// itself, so replaying it on the remaining routes cannot help. The client gets
// the usual all_routes_failed error carrying that upstream status.
func isRequestRejection(status int) bool {
	return status == http.StatusBadRequest || status == http.StatusUnprocessableEntity
}

// lastNetworkAttempt returns the last attempt that reached an upstream.
func lastNetworkAttempt(attempts []AttemptLog) *AttemptLog {
	for i := len(attempts) - 1; i >= 0; i-- {
		a := &attempts[i]
		if a.HTTPStatus != 0 || (a.Diagnostics != nil && a.Diagnostics.ErrorStage != "" && a.Diagnostics.ErrorStage != "prepare") {
			return a
		}
	}
	return nil
}

type playgroundRunKey struct{}

// withPlaygroundRun marks an administrator test: it ignores cooldowns (the
// point is to probe the route) and records the request sent upstream.
func withPlaygroundRun(ctx context.Context) context.Context {
	return context.WithValue(ctx, playgroundRunKey{}, true)
}

func isPlaygroundRun(ctx context.Context) bool {
	marked, _ := ctx.Value(playgroundRunKey{}).(bool)
	return marked
}

package admission

import "context"

// Attach the reservation only inside the handler, after authorization.
// A different process or a downstream header cannot supply this value.
type responseKey struct{}

func (t *Ticket) Bind(ctx context.Context) context.Context {
	return context.WithValue(ctx, responseKey{}, t)
}

// The unmodified execution plan is the bound for a fresh attempt. Request
// bytes and response bytes are distinct: a transport can retain the encoded
// body through GetBody or Response.Request while we stream the answer.
type attemptMemory struct {
	encoded  int64
	selected bool
	response Plan
}

func (a attemptMemory) plan(base Plan) Plan {
	// While another attempt is possible, the wire bytes consume part of the
	// build reservation. A final route no longer needs any encoding scratch.
	// Keep all non-build allowances (tools, media, signatures and saved text).
	used := min(base.build, a.encoded)
	if a.selected && a.encoded > 0 {
		used = base.build
	}
	remaining := base.Growth - used
	return Plan{Held: plus(plus(base.Held, a.encoded), a.response.Held), Growth: max(a.response.Growth, remaining-a.response.Held)}
}

// Encoded accounts only for bytes owned by the encoder. Never use a
// client-supplied length or trigger a second serialization to measure it.
func Encoded(ctx context.Context, capacity int) {
	if capacity > 0 {
		adjust(ctx, func(a *attemptMemory) { a.encoded = int64(capacity) })
	}
}

// Selected retires temporary construction space when the route cannot
// change. Custom encoders without a measurement keep the original budget.
func Selected(ctx context.Context) {
	adjust(ctx, func(a *attemptMemory) { a.selected = true })
}

// Retry atomically replaces the previous body's and response's charges
// with the original preflight budget before the next adapter starts work.
func Retry(ctx context.Context) {
	adjust(ctx, func(a *attemptMemory) { *a = attemptMemory{} })
}

// Observe replaces only response bytes. It cannot remove the request body,
// reset route selection or discard a future retry's reservation.
func Observe(ctx context.Context, held, growth int64) {
	if held >= 0 && growth >= 0 {
		adjust(ctx, func(a *attemptMemory) { a.response = Plan{Held: held, Growth: growth} })
	}
}

// Already dispatched work may be billable. Report overruns without waiting,
// canceling delivery or retrying merely because the memory estimate changed.
func adjust(ctx context.Context, update func(*attemptMemory)) {
	t, ok := ctx.Value(responseKey{}).(*Ticket)
	if !ok {
		return
	}
	m := t.m
	m.mu.Lock()
	defer m.mu.Unlock()
	if t.closed || (t.phase != Execute && t.phase != Cancel) {
		return
	}
	before := t.attempt
	update(&t.attempt)
	if before == t.attempt {
		return
	}
	m.stats.ResponseBytes += t.attempt.response.Held - before.response.Held
	m.stats.PeakResponseBytes = max(m.stats.PeakResponseBytes, m.stats.ResponseBytes)
	next := t.attempt.plan(t.base)
	if next == t.plan {
		return
	}
	prior := t.plan.Held + t.plan.Growth
	t.apply(t.phase, next)
	if next.Held+next.Growth < prior {
		m.dispatch()
	}
}

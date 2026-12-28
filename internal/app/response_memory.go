package app

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/FeatherGate/FeatherGate/internal/admission"
)

// Preparation failures have been handled. A further candidate, dynamic
// reasoning retry or a multimodal stream replay still needs build space.
// Playground can also retain adapter debug data across several attempts.
func settleRequest(ctx context.Context, req ChatRequest, keepBuild, stream bool) {
	if keepBuild || isPlaygroundRun(ctx) || (stream && (req.RequiresImage || req.RequiresAudio)) {
		return
	}
	// Check only roots. Never rescan a large extension to decide whether
	// a dynamic reasoning retry can be ruled out.
	if req.transcription == nil && !req.decisions && (reasoningEffortControlPresent(req.ReasoningEffort) ||
		(req.Raw != nil && !noReasoningRoots(req.Raw))) {
		return
	}
	admission.Selected(ctx)
}

// An upstream may already have started billing. Never re-enter the waiting
// queue, fail over or drop data solely on account of memory pressure. Feed
// known response sizes and actual buffer growth back into the same ledger.
func readProviderBody(ctx context.Context, resp *http.Response, limit int64) ([]byte, error) {
	ceiling := limit + 1 // preserve the existing oversized-response check
	hint := min(resp.ContentLength, ceiling)
	// Keep the original transport's read/cancel behavior. Its context closes
	// the body on cancellation. A completed response must stay a success.
	return admission.ReadResponse(context.WithoutCancel(ctx), io.LimitReader(resp.Body, ceiling), hint, ceiling)
}

type streamBatch struct {
	ctx             context.Context
	decoder         StreamDecoder
	watchdog        *streamWatchdog
	reportsProgress bool
	finishReceived  bool
	usage           Usage
	pending         []firstStreamEvent
	pendingBytes    int
	reported        int
}

func newStreamBatch(ctx context.Context, d StreamDecoder, watchdog *streamWatchdog) *streamBatch {
	b := &streamBatch{ctx: ctx, decoder: d, watchdog: watchdog, usage: Usage{Quality: "unknown"}}
	if reporter, ok := d.(StreamProgressReporter); ok {
		b.reportsProgress = true
		reporter.SetProgressCallback(watchdog.progress)
	}
	if reporter, ok := d.(streamFinishReporter); ok {
		reporter.setFinishCallback(func() { b.finishReceived = true; watchdog.awaitTerminal() })
	}
	return b
}

// The live set includes retained text, ordered pre-output extensions and
// Gemini signature state. Account in steps, without locking for every token.
func (b *streamBatch) observe(bodyCap, frame int) {
	held := bodyCap + b.pendingBytes
	if g, ok := b.decoder.(*geminiStreamDecoder); ok {
		held += g.retained
	}
	const step = 128 << 10
	projected := held + 3*frame
	// A large preamble may leave a final sub-step remainder. Clear it
	// before blocking on the next frame, even within the same bucket.
	if projected/step == b.reported/step && (projected != 0 || b.reported == 0) {
		return
	}
	b.reported = projected
	admission.Observe(b.ctx, int64(held), int64(3*frame))
}

// Read in upstream order, even if a later downstream flush fails. Only
// the built-in decoder can promise signals describe the exact wire chunk.
func (b *streamBatch) read() firstStreamEvent {
	d, text, u, valid, done, err := b.decoder.Next()
	if u != nil {
		b.usage = *u
	}
	err = streamReadError(b.ctx, err)
	if err == nil && !b.reportsProgress {
		if progress, _ := meaningfulStreamOutput(d); progress {
			b.watchdog.progress()
		}
	}
	event := firstStreamEvent{data: d, text: text, valid: valid, done: done, err: err, receivedAt: time.Now()}
	if openAI, ok := b.decoder.(*openAIStreamDecoder); ok {
		event.signals = openAI.last
	}
	return event
}

// Preserve output order until the route is selected. Even a role header
// would commit the response and disallow an otherwise legitimate failover.
func (b *streamBatch) first(hasNext bool) firstStreamEvent {
	for {
		first := b.read()
		if first.err != nil {
			return first
		}
		if !first.valid && !first.done {
			continue
		}
		if !hasNext || b.finishReceived || b.watchdog.hasProgress() || first.done {
			if len(b.pending) > 0 {
				b.pending = append(b.pending, first)
				b.pendingBytes += len(first.data)
				first = b.pop()
			}
			b.observe(0, len(first.data))
			return first
		}
		b.pendingBytes += len(first.data)
		if b.pendingBytes > adapterMaxBodyBytes || len(b.pending) >= 4096 {
			first.err = protocolError("upstream_response_too_large", "upstream sent excessive frames before output")
			return first
		}
		if source, ok := b.decoder.(streamEvidenceProvider); ok {
			first.beforeFinish = !source.StreamEvidence().AllChoicesFinished
		}
		b.pending = append(b.pending, first)
		b.observe(0, 0)
	}
}

func (b *streamBatch) pop() firstStreamEvent {
	e := b.pending[0]
	b.pending[0] = firstStreamEvent{}
	b.pending = b.pending[1:]
	b.pendingBytes -= len(e.data)
	if len(b.pending) == 0 {
		b.pending = nil
	}
	return e
}
func (b *streamBatch) next(bodyCap int) firstStreamEvent {
	b.observe(bodyCap, 0)
	var e firstStreamEvent
	if len(b.pending) == 0 {
		e = b.read()
	} else {
		e = b.pop()
		e.err = streamReadError(b.ctx, e.err)
	}
	b.observe(bodyCap, len(e.data))
	return e
}

# Inference memory admission

The gateway uses one memory target per serving process. The public Chat,
Responses, Conversations, Images, Transcriptions and Decisions handlers and
the admin Playground all use the same [controller](../internal/admission/manager.go).
A large or chunked upload can run alongside other large uploads. There is no
size threshold that grants exclusive access to the reader.

## Configure one target

Use **Settings → Gateway → Memory limit (MiB)**. Leave the field empty for
automatic sizing. Save a whole number from 32 through 1,048,576 to choose an
explicit target. A save takes effect after the settings transaction commits.
Existing work keeps its reservations and active generations can finish.
Changing the target does not allocate that amount of RAM.

| Source | Effective target |
|---|---|
| Automatic | The smaller of 40% of host RAM and 80% of the tightest visible finite cgroup limit. When only one capacity is known, use that one. |
| Automatic fallback | 256 MiB if neither capacity is known. The console identifies this case. |
| Manual | The saved number of MiB, capped at 90% of each detected capacity. If neither is known, the saved value applies. The console displays the effective value and which constraint applied. |

The Linux [sampler](../internal/admission/platform_linux.go) follows the memory
controller through the visible cgroup v1 or v2 hierarchy. It checks available
space separately from capacity. Evaluate pressure at each visible level
against that level's own limit and use the highest result. If usage exceeds
the limit by at most 1%, subtract the full excess from the clean file cache
credit, flooring the result at zero. Larger overruns leave no headroom.
This tolerance never raises a limit or grants extra bytes without credit.
A confirmed unlimited cgroup removes its ceiling. A transient missing reading
does not automatically raise a previously detected ceiling. Other platforms
use Go metrics and the fallback when OS figures are unavailable.

For each finite cgroup, count half of clean inactive file pages and one
eighth of clean active file pages toward headroom. The latter credit is
capped at the smaller of 10% of that level’s limit and 512 MiB. Bound the
combined pages by usage and the reported file total when present. Exclude
dirty, writeback and shared pages from the higher-credit bucket first.
Reclassification after repeated reads should leave room for small requests.
This estimate changes neither the memory target nor host `MemAvailable`.

If a container hides its own memory controller but exposes the host's RAM,
the gateway can only see the host constraint. Check `source`, `limit_bytes`
and `cgroup_bytes` on the running instance. Use an explicit target if needed.

The Go process sets a soft runtime limit at 80% of the effective target with
an 8 MiB floor, respecting a stricter initial `GOMEMLIMIT`. This leaves space
for SQLite and other allocations outside the Go runtime. The gateway target
and Go limit are both soft. See [hard limits and sample sizes](performance.md)
before setting a process or container limit.

## API and migration

- Authenticated `GET /admin/api/settings` and successful `PATCH` responses
  include `memory_limit_mib`, a live `memory` snapshot, and the settings
  `revision`. Send the revision from the latest read. Live measurements do
  not alter it. Concurrent changes can return HTTP 409.
- Send `0` to restore automatic sizing. Omission preserves the stored value
  in patches and imports. Null, fractions and values outside the range fail
  validation. An export carries only the saved memory setting, omitting the live snapshot. Automatic sizing therefore
  follows the destination machine.
- Poll authenticated `GET /admin/api/system/memory` for a snapshot. It does
  not run SQLite's integrity check. `GET /admin/api/system/status` includes
  the same structure at `resources.admission`. Consumers of the old stage
  counters should migrate to the [current fields](performance.md).
- Remove `GATEWAY_CHAT_READ_PARSE_SLOTS`, `GATEWAY_CHAT_ADMISSION_WAITERS`,
  `GATEWAY_CHAT_ADMISSION_WAIT_MS`, `GATEWAY_CHAT_REQUEST_RESOURCE_MIB`
  and `GATEWAY_CHAT_AGGREGATE_RESOURCE_MIB`. At startup these five names
  produce warnings. Their values are neither logged nor applied. An upgraded
  database without a target starts in automatic mode.

Before upgrading, back up the database and export the configuration.
Older builds that reject unknown settings cannot preview files that contain
an unsupported `settings.memory_limit_mib` field, even when it is zero. Use the older
export or remove only that field in a copy and run a fresh preview on the
older server. Reload the console and obtain fresh revisions after a restart.

## Lifecycle

1. Authenticate and check endpoint access. Reject a declared size over the
   existing wire limit before reading. Start a reservation for the incoming
   request. Waits can pause reading so transport backpressure reaches the
   client when the intervening proxy also streams requests.
2. For public requests, [read incrementally](../internal/admission/reader.go). Reserve both the old
   and the new buffer before each copy. Release the old capacity afterwards.
   Length hints do not replace actual byte limits. A short body or missing
   length cannot cause a full-size allocation on arrival. Playground uses a
   metered JSON decoder for the outer envelope. It can return the first
   complete value without waiting for EOF. It follows the server read
   timeout. The public upload timeout does not apply to that envelope.
3. [Scan JSON](../internal/admission/shape.go) from public and inner Playground requests
   before materializing it. Count objects, members, arrays, elements, strings,
   scalar values and possible outgoing escaping, including duplicates and
   unknown extensions. Account for media and multipart replay separately.
4. [Replace the estimate](../internal/admission/estimate.go) as the request
   moves through decoding and execution. Keep the input and retained history
   plus room for serialization, retries, stream events, tools, signatures,
   saved prefixes and any required Playground output. Check route-specific
   requirements before recording the request or contacting the upstream.
5. Adjust the response portion as data arrives. Declared length, live buffer
   capacities, pending events and retained text can increase the pressure.
   The controller does not abort or replay a billable response to save space.
   Release the reservation on completion, error or cancellation.

When an encoder owns the complete outgoing body, charge its buffer capacity
against the build reservation. Keep that body charged through delivery.
Until the route is final, retain space to rebuild it for another attempt.
On retry, reset both outgoing and response accounting to the original
execution budget. Once the route is final, release unused construction
space only. Preserve tool, image, signature and retention allowances.
Playground keeps debug capture space, and unmeasured custom encoders keep
their original build allowance. No transition re-enters admission after
dispatch.

For streaming Chat, the public API and Playground both use the complete
[candidate list](../internal/app/shared_admission.go). When it is nonempty
and every route uses the OpenAI adapter, tool arguments pass through one
event at a time. Tool declarations, tool choice and tool history add no
fixed 2 MiB buffer allowance. Other route sets keep the existing allowance.
The base 256 KiB and the extra 256 KiB for multiple routes still apply.
Each upstream SSE event remains limited to 2 MiB. Frame accounting happens after
decoding, so simultaneous large events can temporarily exceed the target.

| Path | Existing wire bound | Main contributors |
|---|---:|---|
| Chat | 64 MiB | Typed messages, retained extensions, outgoing encoding, optional media, tools and stream state |
| Images | 1 MiB | JSON and image processing space, also reserved for Chat image output |
| Native Responses, Conversations and Decisions POST | 64 MiB | Opaque bytes, decoded fields and outgoing data |
| Native GET, HEAD and DELETE | No input forwarded | Request and response space |
| Public transcription | 32 MiB | Original multipart bytes, metadata, model and boundary rewrite, response |
| Admin Playground | 24 MiB outer envelope | Outer data, selected API's inner request, preview and full answer |

Image generation reserves an additional 48 MiB workspace. A target of
80 MiB or less cannot accommodate that workspace and the request within
the single-request ceiling, even with a very short prompt. The web console
and authenticated management endpoints have their own existing HTTP limits.

The gateway does not silently trim history or impose a message-count ceiling.
The provider remains responsible for its context limit. Existing protocol and
media checks still apply. Public transcription replay can add at most 1 MiB.
Playground multipart generation remains bounded by the smaller of 32 MiB and
twice its inner JSON size plus 1 MiB.

## Decisions and recovery

The controller samples every 200 ms and also recomputes pressure when requests
change reservations. The [pressure calculation](../internal/admission/pressure.go)
takes the maximum of process pressure and any known host and cgroup pressure.
It accounts for new acquisitions before the next sample. It compares the live
ledger plus idle footprint with the estimated working set plus unseen
allocations, then adds future commitments and queue overhead once. It discounts
reusable Go spans and a bounded overlap of retired charges with uncollected
heap objects. Unreclaimed memory can still count toward an OS limit.

| State | Enter | Leave below | Behavior |
|---|---:|---:|---|
| Normal | — | — | Admit work that fits the target and the remaining completion space. |
| Elevated | 70% | 64% | Prefer small new starts. Allow existing uploads and decodes to advance if they fit. |
| High | 85% | 78% | Prefer low incremental demand when all external constraints have ample headroom. |
| Critical | 94% | 88% | Pause ordinary increases. Continue releases, control traffic and active responses. |

Check each increase, including upload growth and the transition to
decoding or execution. If projected pressure reaches 85% or the current
level is high, a new request can proceed immediately only if projected host
and cgroup pressure are below 70% and the process could fit the same
increment a second time while remaining below 90%. Never bypass a protected
older waiter. No special request count, endpoint or payload class is used.

After 250 ms of cumulative waiting, an older request gets priority on the
next dispatch. New starts still stay below 90% and preserve external margins.
Existing holders can make progress below the 94% guard. They need not
yield if a queue entry would cost more than their growth or consume the
last safe space. Yielding alone does not trigger a collection. Critical
pressure still stops ordinary increases.

One request can use at most 60% of the target at admission, possibly less
when the idle process is large. All other partial uploads and decodes must
leave completion space for the largest unfinished request. Its size is tracked
through expansion, shrinkage and release. New waiters must fit within the
smaller of 1.25% of the target and 16 MiB, subject to remaining space. When
the target shrinks, existing queue entries can temporarily exceed this bound.
Requests already holding buffers can still seek additional space. Prolonged
pressure can time out uploads and decodes before inference starts.

If a decoded request has to wait for additional execution space, already
materialized objects move from reserved growth to held bytes without changing
the total. A stalled queue can also suppress allocations and delay natural GC.
The sampler may trigger one collection for a waiting item after checking that
collection could help. It runs outside the lock, waits at least 500 ms between
attempts and grants only against actual readings. `pressure_gc` counts these
additional collections. `single_request_bytes` reports the current admission
ceiling for a single request, including processing space.

The cumulative wait allowance is 2 seconds per ticket. A full byte budget can
refuse a new waiter immediately. Waiting does not hold a database transaction
or an upstream response. A canceled context leaves the queue. Upload timeouts
still apply while waiting for growth during a read.

| Outcome | HTTP | Client action |
|---|---:|---|
| Public wire limit exceeded | 413 `body_too_large` | Reduce the payload. |
| Estimated peak or multipart replay exceeds its bound | 413 `request_too_complex` | Reduce work or review the target. Multipart conversion has a separate bound. |
| Insufficient capacity or wait timeout | 503 `request_capacity_unavailable` | Use `Retry-After: 1` and bounded backoff. |
| Public upload deadline | 408 `request_body_timeout` | Check the upload and its deadline, including pauses for growth. |
| Canceled during public body reading or growth | 400 `request_body_canceled` | Check the client connection. |
| Canceled or expired during admission outside body reading | 408 `request_canceled` | Check the request deadline and cancellation. |

Admission refusals precede request-log reservation, billing and upstream
dispatch. Dashboard request counts alone cannot measure these refusals.

An authorized native cancellation without a query can use reserved management
space for an absent body or an empty JSON object of at most 1 KiB. A bounded
lookahead is accounted separately so stalled probes cannot occupy all
cancellation space. Other bodies follow regular admission. Ownership and key
quota checks still apply. Login, settings and model listings remain accessible
independently of the inference queue. They still need real memory.

SQLite permits a single writer. Request-log reservation and finalization
wait for their turn before borrowing a connection. This wait is scoped to
the database write and uses the caller's context. No log lock spans an
upstream call. See `resources.sqlite.log_write_wait_count` and
`log_write_wait_us` for contention, including canceled waits. Separate
pool counters cover connection checkout. The five-second finalization
deadline includes all these waits.

Use the [memory benchmarks](performance.md#离线复测) to measure slow uploads,
mixed workloads and the progress of small requests during long calls.
The [loopback benchmarks](benchmarks.md) cover startup, idle memory, throughput
and latency with synthetic traffic.

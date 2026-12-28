import { diagnosticsErrorsText } from './i18n/messages/diagnosticsErrors.ts'
import { diagnosticsText as t } from './i18n/messages/diagnostics.ts'
import type { UnfinishedState, AttemptDiagnostics, AttemptReasoning, DeliveryMode, PerformanceMetrics, RequestAttempt, RequestOutcome, RequestReasoning, RequestRecord, StreamDiagnostics, TPSBasis, TPSQuality } from './types.ts'

type UnknownRecord = Record<string, unknown>

function record(value: unknown): UnknownRecord | undefined {
  return value !== null && typeof value === 'object' && !Array.isArray(value) ? value as UnknownRecord : undefined
}

function text(value: unknown): string | undefined {
  return typeof value === 'string' && value.trim() ? value : undefined
}

function finiteNumber(value: unknown, fallback = 0): number {
  const number = Number(value)
  return Number.isFinite(number) ? number : fallback
}

function observedBoolean(value: unknown): boolean | undefined {
  return typeof value === 'boolean' ? value : undefined
}

// Timings and rates are observations. Missing/invalid input must stay missing,
// including strings and null which Number() would otherwise coerce to numbers.
export function nonnegativeNumber(value: unknown): number | undefined {
  return typeof value === 'number' && Number.isFinite(value) && value >= 0 ? value : undefined
}

export function normalizeRequestReasoning(value: unknown): RequestReasoning | undefined {
  const item = record(value)
  if (!item || item.version !== 1 || !['follow', 'force'].includes(String(item.policy_mode)) || !['default', 'model'].includes(String(item.policy_scope)) || typeof item.received_effort !== 'string' || typeof item.effective_effort !== 'string') return undefined
  return {
    version: 1,
    received_effort: item.received_effort,
    ...(record(item.received_parameters) ? { received_parameters: normalizeReasoningParameters(item.received_parameters) } : {}),
    policy_mode: item.policy_mode as RequestReasoning['policy_mode'],
    policy_scope: item.policy_scope as RequestReasoning['policy_scope'],
    policy_effort: typeof item.policy_effort === 'string' ? item.policy_effort : undefined,
    effective_effort: item.effective_effort,
  }
}

const reasoningParameterPaths = new Set([
  'reasoning_effort', 'reasoning.effort',
  'generationConfig.thinkingConfig.thinkingLevel', 'generationConfig.thinkingConfig.thinkingBudget', 'generationConfig.thinkingConfig.includeThoughts',
  'thinking.type', 'thinking.budget_tokens', 'output_config.effort',
  'thinking_budget',
])

for (const prefix of ['thinkingConfig', 'thinking_config', 'generationConfig.thinkingConfig', 'generationConfig.thinking_config', 'generation_config.thinkingConfig', 'generation_config.thinking_config', 'request.generationConfig.thinkingConfig']) {
  for (const field of ['thinkingLevel', 'thinkingBudget', 'includeThoughts', 'thinking_level', 'thinking_budget', 'include_thoughts']) reasoningParameterPaths.add(`${prefix}.${field}`)
}

function normalizeReasoningParameters(value: unknown): Record<string, string | number | boolean> {
  return Object.fromEntries(Object.entries(record(value) ?? {}).filter((entry): entry is [string, string | number | boolean] => {
    const [path, value] = entry
    return reasoningParameterPaths.has(path) && (typeof value === 'string' || typeof value === 'boolean' || typeof value === 'number' && Number.isFinite(value))
  }))
}

function normalizeReasoningFallback(value: unknown): AttemptReasoning['fallback'] {
  const item = record(value)
  const reason_code = text(item?.reason_code)
  const reason = text(item?.reason)
  if (!item || !reason_code || !reason || typeof item.requested_effort !== 'string' || typeof item.effective_effort !== 'string') return undefined
  const status = item.trigger_http_status
  return {
    effective_effort: item.effective_effort, reason_code, reason,
    trigger_http_status: typeof status === 'number' && Number.isInteger(status) && status >= 100 && status <= 599 ? status : undefined,
  }
}

export function normalizeAttemptReasoning(value: unknown): AttemptReasoning | undefined {
  const item = record(value)
  if (!item || !['not_sent', 'prepared', 'dispatch_attempted'].includes(String(item.dispatch_state))) return undefined
  return {
    input_effort: typeof item.input_effort === 'string' ? item.input_effort : '',
    route_effort: typeof item.route_effort === 'string' ? item.route_effort : undefined,
    route_effort_rule: item.route_effort_rule === 'nearest' ? 'nearest' : undefined,
    fallback: normalizeReasoningFallback(item.fallback),
    mapped_effort: typeof item.mapped_effort === 'string' ? item.mapped_effort : '',
    protocol: typeof item.protocol === 'string' ? item.protocol : '',
    upstream_model: typeof item.upstream_model === 'string' ? item.upstream_model : '',
    dispatch_state: item.dispatch_state as AttemptReasoning['dispatch_state'],
    capture_state: item.capture_state === 'captured' || item.capture_state === 'unavailable' ? item.capture_state : undefined,
    parameters: normalizeReasoningParameters(item.parameters),
  }
}

export function reasoningEffortLabel(effort: string | undefined): string {
  return effort === '' ? t('effortUnset') : effort ?? t('notRecorded')
}

export function reasoningDispatchLabel(state: AttemptReasoning['dispatch_state']): string {
  return { not_sent: t('notSent'), prepared: t('prepared'), dispatch_attempted: t('attempted') }[state]
}

const deliveryModes = new Set<DeliveryMode>(['native_stream', 'legacy_stream', 'nonstream_synthesized', 'unknown'])
const tpsBases = new Set<TPSBasis>(['output_arrival', 'legacy', 'unknown'])
const tpsQualities = new Set<TPSQuality>(['real', 'approximate', 'estimated', 'unknown'])
const synthesizedMarker = 'retried with stream=false and synthesized downstream SSE'

export function normalizePerformance(item: UnknownRecord): PerformanceMetrics {
  const synthesized = item.delivery_mode === 'nonstream_synthesized' || (Array.isArray(item.attempts) && item.attempts.some((value) => {
    const changes = record(value)?.parameter_changes
    return Array.isArray(changes) && changes.some((change) => typeof change === 'string' && change.includes(synthesizedMarker))
  }))
  if (synthesized) return { tps: null, tps_quality: 'unknown', delivery_mode: 'nonstream_synthesized', tps_basis: 'unknown' }
  const delivery_mode = deliveryModes.has(item.delivery_mode as DeliveryMode) ? item.delivery_mode as DeliveryMode : 'unknown'
  const tps_basis = tpsBases.has(item.tps_basis as TPSBasis) ? item.tps_basis as TPSBasis : 'unknown'
  const tps = nonnegativeNumber(item.tps) ?? null
  let tps_quality: TPSQuality = tps !== null && tpsQualities.has(item.tps_quality as TPSQuality) ? item.tps_quality as TPSQuality : 'unknown'
  if (tps_quality === 'real' && (tps_basis === 'legacy' || tps_basis === 'output_arrival')) tps_quality = 'approximate'
  return { tps, tps_quality, delivery_mode, tps_basis }
}

export function deliveryModeLabel(mode?: DeliveryMode, explicitNonstream = false): string {
  if (mode === 'nonstream_synthesized') return t('fallbackMode')
  if (mode === 'native_responses') return t('responsesStream')
  if (mode === 'nonstream') return t('nonstream')
  if (mode === 'native_stream') return t('nativeStream')
  if (mode === 'legacy_stream') return t('legacyStream')
  return explicitNonstream ? t('nonstream') : t('unrecordedMode')
}

export function timingLabel(mode?: DeliveryMode): string {
  return mode === 'nonstream_synthesized' ? t('fullWait') : t('ttft')
}

export function attemptDeliveryMode(attempt: RequestAttempt): DeliveryMode {
  if (attempt.diagnostics?.stream?.delivery_mode === 'nonstream_synthesized' || attempt.parameter_changes?.some(change => typeof change === 'string' && change.includes(synthesizedMarker))) return 'nonstream_synthesized'
  return attempt.diagnostics?.stream?.delivery_mode ?? (attempt.diagnostics?.stream?.timing_version === 1 ? 'native_stream' : 'unknown')
}

export function tpsPresentation(metrics: PerformanceMetrics, explicitNonstream = false): { label: string; value: string; description: string } {
  const value = nonnegativeNumber(metrics.tps)
  const measured = value !== undefined && metrics.tps_quality !== undefined && metrics.tps_quality !== 'unknown'
  const rate = measured ? `${value.toFixed(2)} tokens/s` : '—'
  if (metrics.delivery_mode === 'nonstream_synthesized') return { label: t('tpsUnavailable'), value: '—', description: t('tpsFallback') }
  if (metrics.tps_basis === 'legacy') return { label: metrics.tps_quality === 'estimated' ? t('legacyTokenEstimate') : t('legacyEstimate'), value: rate, description: t('legacyNote') }
  if (metrics.tps_basis === 'output_arrival') return {
    label: measured ? (metrics.tps_quality === 'estimated' ? t('approxTokens') : t('approx')) : t('tpsUnavailable'),
    value: rate,
    description: measured
      ? t('arrivalNote')
      : t('arrivalMissing'),
  }
  if (explicitNonstream) return { label: measured ? t('average') : t('tpsMissing'), value: rate, description: t('nonstreamNote') }
  return { label: t('basisMissing'), value: rate, description: t('basisNote') }
}

const requestOutcomes = new Set<RequestOutcome>(['success', 'failed', 'downstream_closed', 'completed_then_closed'])

// The request-level projection is supplied by the server from its explicitly
// finalized attempt. Never reconstruct it from the last or last-success attempt.
export function normalizeDiagnostics(value: unknown): AttemptDiagnostics | undefined {
  const item = record(value)
  if (!item || item.version !== 1) return undefined
  const stream = record(item.stream)
  const reasons = record(stream?.finish_reasons)
  const streamDiagnostics: StreamDiagnostics | undefined = stream ? {
    delivery_mode: deliveryModes.has(stream.delivery_mode as DeliveryMode) ? stream.delivery_mode as DeliveryMode : undefined,
    timing_version: stream.timing_version === 1 ? 1 : undefined,
    headers_ms: nonnegativeNumber(stream.headers_ms),
    first_event_ms: nonnegativeNumber(stream.first_event_ms),
    progress_first_ms: nonnegativeNumber(stream.progress_first_ms),
    progress_last_ms: nonnegativeNumber(stream.progress_last_ms),
    progress_events: nonnegativeNumber(stream.progress_events),
    idle_timeout_ms: nonnegativeNumber(stream.idle_timeout_ms),
    output_first_ms: nonnegativeNumber(stream.output_first_ms),
    output_last_ms: nonnegativeNumber(stream.output_last_ms),
    output_events: nonnegativeNumber(stream.output_events),
    reasoning_observed: observedBoolean(stream.reasoning_observed),
    finish_reasons: Object.fromEntries(Object.entries(reasons ?? {}).flatMap(([choice, reason]) => typeof reason === 'string' ? [[choice, reason]] : [])),
    expected_choices: typeof stream.expected_choices === 'number' && Number.isFinite(stream.expected_choices) && stream.expected_choices > 0 ? stream.expected_choices : undefined,
    all_choices_finished: observedBoolean(stream.all_choices_finished),
    usage_received: observedBoolean(stream.usage_received),
    terminal_received: observedBoolean(stream.terminal_received),
    completion_forwarded: observedBoolean(stream.completion_forwarded),
  } : undefined
  const providerError = safeErrorReader(text(item.provider_error_message))
  return {
    version: 1,
    error_code: text(item.error_code),
    error_stage: text(item.error_stage),
    error_source: text(item.error_source),
    upstream_request_id: text(item.upstream_request_id),
    provider_error_code: text(item.provider_error_code),
    get provider_error_message() { return providerError() || undefined },
    stream: streamDiagnostics,
    request_outcome: requestOutcomes.has(item.request_outcome as RequestOutcome) ? item.request_outcome as RequestOutcome : undefined,
  }
}

// The modes above describe attempts and older records; these are recorded per request with its endpoint.
const requestDeliveryModes = new Set<DeliveryMode>([...deliveryModes, 'native_responses', 'nonstream'])

export function normalizeRequestRecord(item: UnknownRecord): RequestRecord {
  const performance = normalizePerformance(item)
  if (item.endpoint && requestDeliveryModes.has(item.delivery_mode as DeliveryMode)) performance.delivery_mode = item.delivery_mode as DeliveryMode
  return {
    ...performance,
    id: String(item.id ?? ''),
    state: item.state === 'running' || item.state === 'interrupted' ? item.state : undefined,
    started_at: item.started_at as string | number,
    source: item.source === 'playground' ? 'playground' : 'api',
    key_name: String(item.key_name ?? '—'),
    client_model: String(item.model ?? '—'),
    actual_route: text(item.route) ?? null,
    provider: text(item.provider) ?? null,
    success: Boolean(item.success),
    status_code: finiteNumber(item.http_status),
    fallback_count: finiteNumber(item.fallback_count ?? (Array.isArray(item.attempts) ? Math.max(0, item.attempts.length - 1) : 0)),
    duration_ms: nonnegativeNumber(item.duration_ms) ?? 0,
    ttft_ms: nonnegativeNumber(item.ttft_ms) ?? null,
    input_tokens: nonnegativeNumber(item.input_tokens) ?? null,
    output_tokens: nonnegativeNumber(item.output_tokens) ?? null,
    reasoning_tokens: nonnegativeNumber(item.reasoning_tokens) ?? null,
    reasoning: normalizeRequestReasoning(item.reasoning),
    usage_quality: item.usage_quality === 'real' || item.usage_quality === 'estimated' ? item.usage_quality : 'unknown',
    cost: typeof item.cost_nano === 'number' ? (item.cost_nano / 1_000_000_000).toFixed(8) : null,
    cost_quality: typeof item.cost_nano === 'number' ? 'real' : 'unknown',
    error_code: text(item.final_error) ?? null,
    diagnostics: normalizeDiagnostics(item.diagnostics),
    attempts: normalizeAttempts(item.attempts),
    last_attempt: lastNamedAttempt(item.attempts),
    endpoint: text(item.endpoint),
    stream_outcome: text(item.stream_outcome),
    first_event_ms: nonnegativeNumber(item.first_event_ms),
    first_visible_text_ms: nonnegativeNumber(item.first_visible_text_ms),
    cached_input_tokens: nonnegativeNumber(item.cached_input_tokens),
    cache_write_tokens: nonnegativeNumber(item.cache_write_tokens),
    audio_input_tokens: nonnegativeNumber(item.audio_input_tokens),
    audio_duration_seconds: nonnegativeNumber(item.audio_duration_seconds),
    service_tier: text(item.service_tier),
    usage_raw: item.usage_raw ?? undefined,
    content: item.prompt || item.response ? { messages: item.prompt, response: typeof item.response === 'string' ? item.response : undefined } : undefined,
  }
}

function lastNamedAttempt(value: unknown): RequestRecord['last_attempt'] {
  const named = (Array.isArray(value) ? value : []).map(record).filter((item) => text(item?.route_alias)).at(-1)
  return named && { route: String(named.route_alias), provider: String(named.provider_name ?? '') }
}

export function normalizeAttempts(value: unknown): RequestAttempt[] {
  if (!Array.isArray(value)) return []
  return value.flatMap((value, index) => {
    const item = record(value)
    if (!item) return []
    return [{
      ordinal: finiteNumber(item.ordinal, index + 1),
      route: String(item.route_alias ?? '—'),
      provider: String(item.provider_name ?? '—'),
      state: String(item.status ?? 'unknown'),
      upstream_status: typeof item.http_status === 'number' ? item.http_status : null,
      error: text(item.safe_error),
      duration_ms: nonnegativeNumber(item.duration_ms) ?? 0,
      ttft_ms: nonnegativeNumber(item.ttft_ms) ?? null,
      parameter_changes: Array.isArray(item.parameter_changes) ? item.parameter_changes : [],
      diagnostics: normalizeDiagnostics(item.diagnostics),
      reasoning: normalizeAttemptReasoning(item.reasoning),
    }]
  })
}

export interface OutcomePresentation {
  label: string
  tone: 'success' | 'failed' | 'neutral' | 'running' | 'warning'
  description: string
}

function outcomeFor(state: RequestOutcome | UnfinishedState): OutcomePresentation {
  switch (state) {
    case 'success': return { label: t('success'), tone: 'success', description: t('successNote') }
    case 'failed': return { label: t('failed'), tone: 'failed', description: t('failedNote') }
    case 'downstream_closed': return { label: t('closed'), tone: 'neutral', description: t('closedNote') }
    case 'completed_then_closed': return { label: t('closedAfter'), tone: 'neutral', description: t('closedAfterNote') }
    case 'running': return { label: t('running'), tone: 'running', description: t('runningNote') }
    case 'interrupted': return { label: t('interrupted'), tone: 'warning', description: t('interruptedNote') }
  }
}

export function requestOutcome(success: boolean, diagnostics?: AttemptDiagnostics, state?: UnfinishedState): OutcomePresentation {
  if (state) return outcomeFor(state)
  const outcome = diagnostics?.request_outcome
  if (outcome) return outcomeFor(outcome)
  return success
    ? { label: t('success'), tone: 'success', description: t('legacySuccess') }
    : { label: t('failed'), tone: 'failed', description: t('legacyFailure') }
}

export function attemptOutcome(attempt: RequestAttempt): OutcomePresentation {
  // A request can end between attempts; its final outcome is not this attempt's result.
  if (attempt.diagnostics?.error_code === 'downstream_closed') return outcomeFor(attempt.diagnostics.stream?.all_choices_finished && attempt.diagnostics.stream.completion_forwarded ? 'completed_then_closed' : 'downstream_closed')
  if (attempt.state === 'success') return { label: t('attemptComplete'), tone: 'success', description: t('attemptCompleteNote') }
  if (['failed', 'error'].includes(attempt.state)) return { label: t('attemptFailed'), tone: 'failed', description: diagnosticReason(attempt.diagnostics?.error_code) }
  const labels: Record<string, string> = { skipped: t('skipped'), incompatible: t('incompatible'), cancelled: t('cancelled'), canceled: t('cancelled'), pending: t('pending'), unknown: t('notRecorded') }
  return { label: Object.hasOwn(labels, attempt.state) ? labels[attempt.state] : attempt.state, tone: 'neutral', description: '' }
}

export function finalizedAttempt(attempts: RequestAttempt[]): RequestAttempt | undefined {
  const finalized = attempts.filter((attempt) => attempt.diagnostics?.request_outcome !== undefined)
  return finalized.length === 1 ? finalized[0] : undefined
}

export function httpStatusLabel(value?: number | null): string {
  return typeof value === 'number' && Number.isFinite(value) && value > 0 ? `HTTP ${value}` : t('noStatus')
}

// Only the server's finalized request projection may explain the final failure.
// Earlier failed routes remain visible in their own attempt details.
const requestErrors = new Set<string>([
  'no_compatible_routes', 'forced_reasoning_unavailable', 'unsupported_output_modality', 'unsupported_parameter',
  'invalid_parameter', 'invalid_request', 'request_too_large', 'conflicting_output_modalities', 'image_streaming_not_supported',
  'image_tools_not_supported', 'invalid_image_config', 'unsupported_image_parameter', 'invalid_prompt',
] satisfies Array<keyof typeof diagnosticsErrorsText.catalog>)

export function playgroundErrorText(error?: string | null, diagnostics?: AttemptDiagnostics, upstreamStatus?: number | null): string {
  const message = safeErrorText(diagnostics?.provider_error_message)
  if (message && diagnostics?.request_outcome === 'failed' && diagnostics.error_source === 'upstream') {
    const status = typeof upstreamStatus === 'number' && Number.isFinite(upstreamStatus) && upstreamStatus > 0 ? `HTTP ${upstreamStatus} · ` : ''
    return `${status}${message}`
  }
  if (error === 'all_routes_failed') return t('allFailed')
  return error && requestErrors.has(error) ? diagnosticReason(error) : safeErrorText(error)
}

export function diagnosticReason(code?: string): string {
  if (!code) return ''
  return Object.hasOwn(diagnosticsErrorsText.catalog, code) ? diagnosticsErrorsText(code as keyof typeof diagnosticsErrorsText.catalog) : t('unrecognized')
}

const stageLabels = {
  prepare: 'prepare', connect: 'connect', headers: 'headers', first_event: 'firstEvent', first_progress: 'firstProgress',
  stream: 'stream', decode: 'decode', response_body: 'body', downstream_write: 'downstreamWrite', complete: 'complete',
} as const
const sourceLabels = { downstream: 'downstreamClient', upstream: 'upstreamService', gateway: 'gateway' } as const

export function diagnosticStage(stage?: string): string {
  if (!stage) return t('notRecorded')
  return Object.hasOwn(stageLabels, stage) ? t(stageLabels[stage as keyof typeof stageLabels]) : stage
}

export function diagnosticSource(source?: string): string {
  if (!source) return t('notRecorded')
  return Object.hasOwn(sourceLabels, source) ? t(sourceLabels[source as keyof typeof sourceLabels]) : source
}

export function observedLabel(value?: boolean): string {
  return value === true ? t('yes') : value === false ? t('no') : t('notRecorded')
}

const finishLabels = {
  stop: 'normalStop', end_turn: 'endTurn', stop_sequence: 'stopSequence', tool_calls: 'toolCalls', function_call: 'functionCall',
  length: 'length', max_tokens: 'maxTokens', content_filter: 'contentFilter', stop_reason: 'stop',
  STOP: 'normalStop', MAX_TOKENS: 'maxTokens', SAFETY: 'safety', RECITATION: 'recitation', BLOCKLIST: 'blocklist',
  PROHIBITED_CONTENT: 'prohibited', MALFORMED_FUNCTION_CALL: 'malformed', OTHER: 'other',
} as const

export function finishReasonLabel(reason: string): string {
  if (!Object.hasOwn(finishLabels, reason)) return safeErrorText(reason)
  return `${reason} · ${t(finishLabels[reason as keyof typeof finishLabels])}`
}

// Supplemental server-sanitized error text stays plain text and bounded. HTML
// error pages are intentionally summarized instead of filling the detail view.
export function safeErrorText(value?: string | null): string {
  return safeErrorReader(value)()
}

// Discard the original HTML immediately. Only the neutral placeholder follows language changes.
export function safeErrorReader(value?: string | null): () => string {
  if (!value) return () => ''
  if (/<\/?[a-z][^>]*>|<!doctype/i.test(value)) return () => t('htmlOmitted')
  const normalized = value.replace(/[\u0000-\u0008\u000B\u000C\u000E-\u001F]/g, '').trim()
  const message = normalized.length > 700 ? `${normalized.slice(0, 700)}…` : normalized
  return () => message
}

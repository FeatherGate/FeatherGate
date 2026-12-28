import { diagnosticsTraceText as t } from './i18n/messages/diagnosticsTrace.ts'
// Explains how the reasoning effort a client asked for became the one sent upstream: the key policy
// first, then the levels the Route declares, then the Route's own mapping.
import type { AttemptReasoning, RequestAttempt, RequestReasoning } from './types.ts'

type Step =
  | { kind: 'nearest' | 'map'; from: string; to: string }
  | { kind: 'omit'; note: string; short: string; status?: number }

// [full reason, short form for the request list]
const omittedReasons: Record<string, () => [string, string]> = {
  invalid_client_effort: () => [t('invalid'), t('invalidShort')],
  model_reasoning_unsupported: () => [t('unsupported'), t('unsupportedShort')],
  model_effort_unsupported: () => [t('noLevels'), t('noLevelsShort')],
  adapter_effort_unsupported: () => [t('protocol'), t('protocolShort')],
  adapter_wire_mismatch: () => [t('wire'), t('protocolShort')],
  adapter_native_controls_unsupported: () => [t('native'), t('nativeShort')],
  upstream_reasoning_rejected: () => [t('rejected'), t('rejectedShort')],
}

const effortLabel = (effort: string | undefined) => effort || t('unspecified')

// The value present in the request body that was built for the upstream.
function sentEffort(reasoning: AttemptReasoning): { state: 'sent' | 'omitted' | 'unknown'; label: string } {
  if (reasoning.capture_state !== 'captured') return { state: 'unknown', label: t('notRecorded') }
  const { parameters } = reasoning
  for (const path of ['reasoning_effort', 'generationConfig.thinkingConfig.thinkingLevel', 'output_config.effort']) {
    const value = parameters[path]
    if (typeof value === 'string') return { state: 'sent', label: value }
  }
  if (parameters['generationConfig.thinkingConfig.thinkingBudget'] === 0 || parameters['thinking.type'] === 'disabled') return { state: 'sent', label: 'none' }
  const entries = Object.entries(parameters)
  return entries.length
    ? { state: 'sent', label: entries.map(([path, value]) => `${path}=${JSON.stringify(value)}`).join(', ') }
    : { state: 'omitted', label: t('omitted') }
}

function steps(reasoning: AttemptReasoning): Step[] {
  const { input_effort: input, mapped_effort: mapped, fallback } = reasoning
  // 2026.10.27.1 briefly recorded the nearest level as a fallback.
  if (fallback?.reason_code === 'model_effort_nearest') return [{ kind: 'nearest', from: input, to: fallback.effective_effort }]
  if (fallback) {
    const [note, short] = Object.hasOwn(omittedReasons, fallback.reason_code)
      ? omittedReasons[fallback.reason_code]()
      : [fallback.reason, fallback.reason]
    return [{ kind: 'omit', note, short, status: fallback.trigger_http_status }]
  }
  const route = reasoning.route_effort ?? input
  const result: Step[] = []
  if (reasoning.route_effort_rule === 'nearest' && route !== input) result.push({ kind: 'nearest', from: input, to: route })
  if (mapped && route && mapped !== route) result.push({ kind: 'map', from: route, to: mapped })
  return result
}

function conversion(reasoning: AttemptReasoning): string {
  const [first, ...rest] = steps(reasoning)
  if (!first) return ''
  if (first.kind === 'omit') return t('omission', { reason: first.note }) + (first.status ? t('status', { status: first.status }) : '')
  return [first, ...rest].reduce((text, step) => {
    if (step.kind === 'omit') return text
    return `${text} → ${step.to}${step.kind === 'nearest' ? t('nearest', { from: step.from }) : t('mapped')}`
  }, effortLabel(first.from))
}

// The attempt that explains the answer: the last successful one, else the last one dispatched.
function finalAttempt(attempts: RequestAttempt[]): AttemptReasoning | undefined {
  const recorded = attempts.flatMap(({ state, reasoning }) => (reasoning ? [{ state, reasoning }] : []))
  const last = recorded.filter(({ state }) => state === 'success').at(-1)
    ?? recorded.filter(({ reasoning }) => reasoning.dispatch_state === 'dispatch_attempted').at(-1)
    ?? recorded.at(-1)
  return last?.reasoning
}

export function attemptTrace(reasoning: AttemptReasoning | undefined): string {
  if (!reasoning) return ''
  const { state, label } = sentEffort(reasoning)
  const value = state === 'omitted' ? t('noParameters') : label
  const sent = state === 'unknown' ? t('missingCapture', { value: effortLabel(reasoning.mapped_effort) })
    : reasoning.dispatch_state !== 'dispatch_attempted' ? t('planned', { value })
      : state === 'omitted' ? value : t('sent', { value })
  const converted = conversion(reasoning)
  return t('trace', { effort: effortLabel(reasoning.input_effort), sent }) + (converted ? ` · ${converted}` : '')
}

export function finalAttemptTrace(attempts: RequestAttempt[]): string {
  return attemptTrace(finalAttempt(attempts))
}

export interface ReasoningTag {
  tone: 'neutral' | 'warn'
  text: string
}

// The request list. Warnings mark changes the client can avoid by asking for another level;
// key policies and Route mappings are intended.
export function listTrace(request: RequestReasoning | undefined, attempts: RequestAttempt[]): { text: string; title: string; tags: ReasoningTag[] } | null {
  const final = finalAttempt(attempts)
  if (!request && !final) return null
  const received = request ? request.received_effort : final?.input_effort
  const tags: ReasoningTag[] = request?.policy_mode === 'force' ? [{ tone: 'neutral', text: t('forced', { effort: effortLabel(request.policy_effort) }) }] : []
  for (const step of final ? steps(final) : []) {
    if (step.kind === 'omit') tags.push({ tone: 'warn', text: t('omittedShort', { reason: step.short }) })
    else if (step.kind === 'nearest') tags.push({ tone: 'warn', text: t('nearestShort', { from: step.from }) })
    else tags.push({ tone: 'neutral', text: t('mappedShort', { from: step.from, to: step.to }) })
  }
  const sent = final && sentEffort(final)
  const changed = sent?.state === 'sent' ? sent.label !== received : sent?.state === 'omitted' && Boolean(received)
  const text = effortLabel(received) + (changed ? ` → ${sent?.state === 'sent' ? sent.label : t('upstreamDefault')}` : '')
  return { text, title: attemptTrace(final), tags }
}

// The request detail, as label and value pairs.
export function requestTrace(request: RequestReasoning | undefined, attempts: RequestAttempt[]): Array<[string, string]> | null {
  const final = finalAttempt(attempts)
  if (!request && !final) return null
  const sent = final ? sentEffort(final).label : t('notRecorded')
  const forced = request?.policy_mode === 'force'
    ? t('forceEffort', { effort: effortLabel(request.policy_effort), scope: request.policy_scope === 'model' ? t('modelScope') : t('defaultScope') }) : t('follow')
  return [
    [t('client'), request ? effortLabel(request.received_effort) : t('history')],
    [t('keyPolicy'), request ? forced : t('history')],
    [t('upstream'), final && final.dispatch_state !== 'dispatch_attempted' ? t('unsent', { value: sent }) : sent],
    [t('conversion'), (final && conversion(final)) || t('unchanged')],
  ]
}

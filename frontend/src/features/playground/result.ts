import { playgroundOutputText as t } from '../../i18n/messages/playgroundOutput.ts'
import { nonnegativeNumber, normalizeAttempts, normalizeDiagnostics, normalizePerformance, safeErrorReader } from '../../diagnostics.ts'
import { parsePlaygroundMedia, sanitizePlaygroundDebug, type PlaygroundImage, type PlaygroundImagePreview, type PlaygroundOutputMode } from '../../playground.ts'
import type { AttemptDiagnostics, PerformanceMetrics, RequestAttempt } from '../../types.ts'
import { isConversation, type PlaygroundAPI, type PlaygroundRequest } from './request.ts'

export interface Decision {
  type?: unknown
  name?: unknown
  choice?: unknown
  score?: unknown
  probability?: unknown
  confidence?: unknown
  probabilities?: unknown
}

export interface CostBreakdown {
  uncached_input_tokens?: number
  cached_input_tokens?: number
  cache_write_tokens?: number
  audio_input_tokens?: number
  output_tokens?: number
  audio_duration_ms?: number
  long_context?: boolean
}

export interface PlaygroundResult extends PerformanceMetrics {
  api: PlaygroundAPI
  output_mode: PlaygroundOutputMode
  stream_requested: boolean
  success: boolean
  request_id?: string
  run_as_key?: string
  diagnostics?: AttemptDiagnostics
  attempts: RequestAttempt[]
  upstream_requests: Array<{ ordinal: number; method: string; url: string; body: unknown }>
  content: string
  images: PlaygroundImagePreview[]
  rejected_images: number
  answers: Decision[]
  actual_route?: string
  http_status?: number
  duration_ms?: number
  ttft_ms?: number
  usage: { input_tokens?: number; output_tokens?: number; cached_input_tokens?: number; audio_duration_ms?: number; service_tier?: string; quality: 'real' | 'estimated' | 'unknown' }
  cost_nano?: number
  cost_breakdown?: CostBreakdown
  error?: string
  debug: unknown
  // What was asked and answered, to continue the conversation. Only after a successful one.
  turn: { user: unknown; text: string } | null
}

const string = (value: unknown) => (typeof value === 'string' && value ? value : undefined)

export function playgroundResult(
  payload: Record<string, unknown>,
  { api, output, request, preview }: { api: PlaygroundAPI; output: PlaygroundOutputMode; request: PlaygroundRequest; preview: (images: PlaygroundImage[]) => PlaygroundImagePreview[] },
): PlaygroundResult {
  const usage = (payload.usage && typeof payload.usage === 'object' ? payload.usage : {}) as Record<string, unknown>
  const attempts = Array.isArray(payload.attempts) ? payload.attempts : []
  const media = parsePlaygroundMedia(payload)
  const success = Boolean(payload.success)
  const error = typeof payload.error === 'string' ? safeErrorReader(payload.error) : undefined
  const messages = (api === 'responses' ? request.input : request.messages) as unknown[]
  return {
    ...normalizePerformance(payload),
    api, output_mode: output, stream_requested: request.stream === true, success,
    request_id: string(payload.request_id), run_as_key: string(payload.run_as_key),
    diagnostics: normalizeDiagnostics(payload.diagnostics), attempts: normalizeAttempts(attempts),
    upstream_requests: Array.isArray(payload.upstream_requests) ? payload.upstream_requests : [],
    content: media.text, images: preview(media.images), rejected_images: media.rejectedImages,
    answers: Array.isArray(payload.answers) ? payload.answers.filter((answer) => answer && typeof answer === 'object') : [],
    actual_route: typeof payload.actual_route === 'string' ? payload.actual_route : undefined,
    http_status: typeof payload.http_status === 'number' ? payload.http_status : undefined,
    duration_ms: nonnegativeNumber(payload.duration_ms), ttft_ms: nonnegativeNumber(payload.ttft_ms),
    usage: {
      input_tokens: nonnegativeNumber(usage.input_tokens), output_tokens: nonnegativeNumber(usage.output_tokens), cached_input_tokens: nonnegativeNumber(usage.cached_input_tokens),
      audio_duration_ms: nonnegativeNumber(usage.audio_duration_ms), service_tier: string(usage.service_tier),
      quality: usage.quality === 'real' || usage.quality === 'estimated' ? usage.quality : 'unknown',
    },
    cost_nano: nonnegativeNumber(payload.cost_nano), cost_breakdown: (payload.cost_breakdown ?? undefined) as CostBreakdown | undefined,
    get error() { return error?.() },
    debug: sanitizePlaygroundDebug({
      request_id: payload.request_id, usage_raw: payload.usage_raw, cost_breakdown: payload.cost_breakdown, diagnostics: payload.diagnostics, attempts, raw_sse: payload.raw_sse, response: payload.response,
      images: media.images.map(({ mime_type, bytes }) => ({ mime_type, bytes })), rejected_images: media.rejectedImages, credentials_persisted: payload.credentials_persisted,
    }),
    turn: success && output === 'text' && isConversation(api) ? { user: messages.at(-1), text: media.text } : null,
  }
}

// The answer as a message of the history field, in the format of the API it came from.
export function appendTurn(history: unknown[], { api, turn }: PlaygroundResult): string {
  const content = api === 'responses' ? [{ type: 'output_text', text: turn?.text }] : turn?.text
  return JSON.stringify([...history, turn?.user, { role: 'assistant', content }], null, 2)
}

// Small test runs cost fractions of a cent: at least four and up to eight decimals.
export function formatTestCost(nano?: number): string {
  if (nano === undefined) return t('costMissing')
  const [whole, fraction] = (nano / 1e9).toFixed(8).split('.')
  return `Cost $${whole}.${fraction.replace(/0+$/, '').padEnd(4, '0')}`
}

export function costParts(cost: CostBreakdown): string {
  return [
    t('uncachedInput', { n: cost.uncached_input_tokens ?? 0 }), t('cachedInput', { n: cost.cached_input_tokens ?? 0 }), t('cacheWrite', { n: cost.cache_write_tokens ?? 0 }),
    cost.audio_input_tokens ? t('audioInput', { n: cost.audio_input_tokens }) : '', t('output', { n: cost.output_tokens ?? 0 }),
    cost.audio_duration_ms ? t('audioDuration', { seconds: (cost.audio_duration_ms / 1000).toFixed(1) }) : '', cost.long_context ? t('longContext') : '',
  ].filter(Boolean).join(' · ')
}

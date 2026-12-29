import { usageText as t } from '../../i18n/messages/usage.ts'
import type { UsageMetrics } from './types.ts'
import { formatCompact, formatDuration, formatMoney, formatNumber, formatRatio } from '../../format.ts'

export interface Metric {
  label: string
  get: (values: UsageMetrics) => number | null
  format: (value: number | null | undefined) => string
  // Additive metrics are drawn as stacked bars and can be totalled; rates and percentiles cannot.
  additive: boolean
  ceiling?: number
}

const sum = (label: () => string, get: Metric['get'], format: Metric['format']): Metric => ({ get label() { return label() }, get, format, additive: true })
const latency = (label: () => string, get: Metric['get']): Metric => ({ get label() { return label() }, get, format: formatDuration, additive: false })

export const metrics = {
  cost: sum(() => t('cost'), (m) => m.cost_nano, formatMoney),
  tokens: sum(() => t('totalTokens'), (m) => m.total_tokens, formatCompact),
  input_tokens: sum(() => t('inputTokens'), (m) => m.input_tokens, formatCompact),
  output_tokens: sum(() => t('outputTokens'), (m) => m.output_tokens, formatCompact),
  cached_input_tokens: sum(() => t('cachedTokens'), (m) => m.cached_input_tokens, formatCompact),
  reasoning_tokens: sum(() => t('reasoningTokens'), (m) => m.reasoning_tokens, formatCompact),
  savings: sum(() => t('savings'), (m) => m.savings_nano, formatMoney),
  requests: sum(() => t('requestCount'), (m) => m.requests, formatNumber),
  failures: sum(() => t('failureCount'), (m) => m.failures, formatNumber),
  success_rate: { get label() { return t('successRate') }, get: (m) => m.success_rate, format: formatRatio, additive: false, ceiling: 1 } as Metric,
  duration_p50: latency(() => t('latency', { quantile: 'p50' }), (m) => m.duration_p50_ms),
  duration_p95: latency(() => t('latency', { quantile: 'p95' }), (m) => m.duration_p95_ms),
  duration_p99: latency(() => t('latency', { quantile: 'p99' }), (m) => m.duration_p99_ms),
  ttft_p50: latency(() => 'TTFT p50', (m) => m.ttft_p50_ms),
  ttft_p95: latency(() => 'TTFT p95', (m) => m.ttft_p95_ms),
  ttft_p99: latency(() => 'TTFT p99', (m) => m.ttft_p99_ms),
}
export type MetricKey = keyof typeof metrics

export interface Change {
  direction: 'up' | 'down' | 'flat'
  text: string
}

// The relative change against the previous period, or null when there is nothing to compare with.
export function relativeChange(current: number | null | undefined, previous: number | null | undefined): number | null {
  if (typeof current !== 'number' || typeof previous !== 'number' || previous === 0) return null
  return (current - previous) / Math.abs(previous)
}

export function describeChange(change: number | null): Change | null {
  if (change === null) return null
  if (Math.abs(change) < 0.0005) return { direction: 'flat', text: t('flat') }
  const percent = Math.abs(change * 100)
  const text = percent >= 1000 ? '>999' : percent.toFixed(percent >= 10 ? 0 : 1)
  return change > 0 ? { direction: 'up', text: `↑ ${text}%` } : { direction: 'down', text: `↓ ${text}%` }
}

export function share(part: number, whole: number): number | null {
  return whole > 0 ? part / whole : null
}

// Compare the same requests at current route prices, with and without cache hits.
// Historical cost_nano may use different prices and cover a different set of requests.
export function cacheSavingsRate({ cost_breakdown: costs, savings_nano: saved }: Pick<UsageMetrics, 'cost_breakdown' | 'savings_nano'>) {
  if (!costs || !costs.requests || saved == null || saved <= 0) return null
  const actual = costs.input_cost_nano + costs.cached_input_cost_nano + costs.cache_write_cost_nano
    + (costs.audio_input_cost_nano ?? 0) + costs.output_cost_nano + (costs.audio_duration_cost_nano ?? 0)
  return share(saved, actual + saved)
}

// GET /admin/api/usage, see docs/usage-api.md and internal/app/usage_analytics.go.
export type Dimension = 'key' | 'model' | 'route' | 'provider' | 'source' | 'cost_type' | 'outcome' | 'failure_kind' | 'effort' | 'endpoint' | 'delivery' | 'stream_outcome'
export type RangeKey = 'today' | '24h' | '7d' | '30d' | '90d' | 'all' | 'custom'
export type Bucket = 'hour' | 'day' | 'week'
export type Filters = Partial<Record<Dimension, string>>
type Amount = number | null

export interface CostBreakdown {
  requests: number
  input_cost_nano: number
  cached_input_cost_nano: number
  cache_write_cost_nano: number
  audio_input_cost_nano?: number
  output_cost_nano: number
  audio_duration_cost_nano?: number
  uncached_input_tokens: number
  cached_input_tokens: number
  cache_write_tokens: number
  audio_input_tokens?: number
  output_tokens: number
  audio_duration_ms?: number
}

export interface UsageMetrics {
  requests: number
  successes: number
  failures: number
  running: number
  success_rate: Amount
  input_tokens: number
  cached_input_tokens: number
  cache_write_tokens: number
  output_tokens: number
  reasoning_tokens: number
  total_tokens: number
  estimated_requests: number
  paid_requests: number
  unpriced_successes: number
  cost_nano: Amount
  savings_nano: Amount
  cost_breakdown?: CostBreakdown | null
  duration_p50_ms: Amount
  duration_p95_ms: Amount
  duration_p99_ms: Amount
  ttft_p50_ms: Amount
  ttft_p95_ms: Amount
  ttft_p99_ms: Amount
  first_event_p50_ms: Amount
  first_event_p95_ms: Amount
  first_event_samples: number
  first_text_p50_ms: Amount
  first_text_p95_ms: Amount
  first_text_samples: number
}

export interface UsageRow extends UsageMetrics {
  group: string
  group2?: string
  previous?: UsageMetrics | null
}

export interface UsageSeries {
  split: string
  buckets: Array<{ start: string }>
  groups: Array<{ value: string; other?: boolean; points: UsageMetrics[] }>
}

export interface UsageRoute {
  provider?: string
  cost_type: string
  input_price_nano?: Amount
  output_price_nano?: Amount
  cached_input_price_nano?: Amount
}

export interface UsageData {
  range: { from: string; to: string; bucket: Bucket; timezone?: string }
  totals: UsageMetrics
  previous: UsageMetrics
  series: UsageSeries
  rows: UsageRow[]
  rows_truncated?: boolean
  options?: Partial<Record<Dimension, Array<{ value: string; requests: number; id?: number }>>>
  routes?: Record<string, UsageRoute>
}

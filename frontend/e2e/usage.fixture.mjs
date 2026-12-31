// Synthetic GET /admin/api/usage responses. Fields follow usageAgg.json and UsageAnalytics in
// internal/app/usage_analytics.go. Values are fixed per dimension: filters are echoed back but
// do not change the numbers, because aggregation is covered by the Go tests.

export const NOW = '2026-12-20T10:30:00.000Z' // 18:30 in Asia/Shanghai

export function metrics(values = {}) {
  return {
    requests: 0, successes: 0, failures: 0, running: 0, interrupted: 0, success_rate: null,
    input_tokens: 0, cached_input_tokens: 0, cache_write_tokens: 0, output_tokens: 0, reasoning_tokens: 0, total_tokens: 0,
    estimated_requests: 0, cost_nano: null, priced_requests: 0, unpriced_successes: 0, paid_requests: 0,
    savings_nano: null, cost_breakdown: null,
    duration_p50_ms: null, duration_p95_ms: null, duration_p99_ms: null, ttft_p50_ms: null, ttft_p95_ms: null, ttft_p99_ms: null,
    first_event_p50_ms: null, first_event_p95_ms: null, first_text_p50_ms: null, first_text_p95_ms: null,
    ttft_samples: 0, first_event_samples: 0, first_text_samples: 0,
    ...values,
  }
}

export function breakdown(values = {}) {
  return {
    requests: 0, uncached_input_tokens: 0, cached_input_tokens: 0, cache_write_tokens: 0, audio_input_tokens: 0, output_tokens: 0, audio_duration_ms: 0,
    input_cost_nano: 0, cached_input_cost_nano: 0, cache_write_cost_nano: 0, audio_input_cost_nano: 0, output_cost_nano: 0, audio_duration_cost_nano: 0,
    ...values,
  }
}

const totals = metrics({
  requests: 197, successes: 184, failures: 11, running: 2, success_rate: 184 / 195,
  input_tokens: 2_000_000, cached_input_tokens: 800_000, cache_write_tokens: 50_000, output_tokens: 120_000, reasoning_tokens: 30_000, total_tokens: 2_120_000,
  estimated_requests: 3, cost_nano: 4_250_000_000, priced_requests: 174, unpriced_successes: 10, paid_requests: 120, savings_nano: 540_000_000,
  cost_breakdown: breakdown({
    requests: 120, uncached_input_tokens: 1_200_000, input_cost_nano: 2_400_000_000, cached_input_tokens: 800_000, cached_input_cost_nano: 160_000_000,
    cache_write_tokens: 50_000, cache_write_cost_nano: 125_000_000, output_tokens: 120_000, output_cost_nano: 1_565_000_000,
  }),
  duration_p50_ms: 850, duration_p95_ms: 12_400, duration_p99_ms: 30_000, ttft_p50_ms: 420, ttft_p95_ms: 1800, ttft_p99_ms: 2500, ttft_samples: 150,
})

const previous = metrics({
  requests: 394, successes: 394, success_rate: 1, input_tokens: 2_000_000, output_tokens: 120_000, total_tokens: 2_120_000,
  cost_nano: 3_400_000_000, priced_requests: 394, paid_requests: 394, duration_p50_ms: 800, duration_p95_ms: 10_000, duration_p99_ms: 20_000,
})

const routeRows = [
  {
    group: 'route-alpha',
    ...metrics({
      requests: 120, successes: 114, failures: 6, success_rate: 0.95, input_tokens: 1_500_000, cached_input_tokens: 600_000, cache_write_tokens: 50_000,
      output_tokens: 90_000, reasoning_tokens: 30_000, total_tokens: 1_590_000, cost_nano: 4_250_000_001, priced_requests: 114, paid_requests: 120, savings_nano: 540_000_000,
      duration_p50_ms: 900, duration_p95_ms: 12_400, duration_p99_ms: 30_000, ttft_p50_ms: 420, ttft_p95_ms: 1800, ttft_p99_ms: 2500, ttft_samples: 110,
    }),
    previous: metrics({ requests: 100, cost_nano: 5_000_000_000 }),
  },
  // Free, and absent from the previous period.
  {
    group: 'route-free',
    ...metrics({ requests: 60, successes: 60, success_rate: 1, input_tokens: 500_000, cached_input_tokens: 200_000, output_tokens: 30_000, total_tokens: 530_000,
      cost_nano: 0, priced_requests: 60, duration_p50_ms: 100, duration_p95_ms: 200, duration_p99_ms: 300 }),
  },
  // Successes without a price; the name needs CSV quoting.
  {
    group: 'route, "beta"',
    ...metrics({ requests: 10, successes: 10, success_rate: 1, unpriced_successes: 10, duration_p50_ms: 1000, duration_p95_ms: 2000, duration_p99_ms: 3000 }),
    previous: metrics({ requests: 10 }),
  },
  // Requests that never reached a route.
  { group: '__none__', ...metrics({ requests: 7, failures: 5, running: 2, success_rate: 0 }) },
]

const options = {
  key: [{ value: 'alice', requests: 150, id: 11 }, { value: 'Playground', requests: 47 }],
  model: [{ value: 'chat-large', requests: 120 }, { value: 'chat-small', requests: 77 }],
  route: [{ value: 'route-alpha', requests: 120, id: 21 }, { value: 'route-free', requests: 60, id: 22 }, { value: 'route, "beta"', requests: 10, id: 23 }, { value: '__none__', requests: 7 }],
  provider: [{ value: 'provider-one', requests: 190, id: 31 }, { value: '__none__', requests: 7 }],
  source: [{ value: 'api', requests: 150 }, { value: 'playground', requests: 47 }],
  cost_type: [{ value: 'paid', requests: 120 }, { value: 'free', requests: 60 }, { value: 'unknown', requests: 10 }, { value: 'none', requests: 7 }],
  outcome: [{ value: 'success', requests: 184 }, { value: 'failure', requests: 11 }, { value: 'running', requests: 2 }],
  failure_kind: [{ value: 'none', requests: 186 }, { value: 'timeout_idle', requests: 11 }],
  effort: [{ value: 'unspecified', requests: 100 }, { value: 'high', requests: 97 }],
  endpoint: [{ value: '/v1/chat/completions', requests: 190 }, { value: 'unknown', requests: 7 }],
  delivery: [{ value: 'native_stream', requests: 190 }, { value: 'unknown', requests: 7 }],
  stream_outcome: [{ value: 'complete', requests: 180 }, { value: 'none', requests: 17 }],
}

const routes = {
  'route-alpha': { route_id: 21, provider: 'provider-one', cost_type: 'paid', input_price_nano: 2_000_000_000, output_price_nano: 10_000_000_000,
    cached_input_price_nano: 200_000_000, cache_write_price_nano: null, audio_input_price_nano: null, audio_minute_price_nano: null, long_context_threshold_tokens: null },
  'route-free': { route_id: 22, provider: 'provider-one', cost_type: 'free', input_price_nano: null, output_price_nano: null,
    cached_input_price_nano: null, cache_write_price_nano: null, audio_input_price_nano: null, audio_minute_price_nano: null, long_context_threshold_tokens: null },
}

function rowsFor(group, group2) {
  const rows = group === 'route' ? routeRows : options[group].map(option => ({
    group: option.value,
    ...metrics({ requests: option.requests, successes: option.requests, success_rate: 1, first_event_p50_ms: 210, first_event_p95_ms: 640, first_event_samples: option.requests }),
  }))
  return group2 ? rows.map(row => ({ ...row, group2: options[group2][0].value })) : rows
}

const point = (cost, success_rate) => metrics({ requests: cost + 1, cost_nano: cost * 1e9, success_rate })
// The three illustrative calendar days have no clock change in our test zones.
// Transition scenarios supply their own exact hourly boundaries.
function sampleDays(zone = 'Asia/Shanghai') {
  const fmt = new Intl.DateTimeFormat('en', { timeZone: zone, timeZoneName: 'longOffset' })
  return [18, 19, 20].map(day => {
    const offset = fmt.formatToParts(Date.UTC(2026, 11, day)).find(p => p.type === 'timeZoneName').value
    return { start: '2026-12-' + day + 'T00:00:00' + (offset === 'GMT' ? 'Z' : offset.slice(3)) }
  })
}

export function usageResponse(query, changes = {}) {
  const { from, to, timezone = 'Asia/Shanghai', all_time, group, group2 = '', split = '', metric, bucket, end_exclusive, distinct_names, ...rest } = query
  const span = Date.parse(to) - Date.parse(from)
  const previousFrom = new Date(Date.parse(from) - span).toISOString()
  const groups = split
    ? [
        { value: options[split][0].value, points: [point(1, 1), point(2, 0.5), point(0, null)] },
        { value: options[split][1].value, points: [point(0, null), point(3, 0.8), point(0, null)] },
        { value: '__other__', points: [point(0, null), point(1, 1), point(0, null)] },
      ]
    : [{ value: '__all__', points: [point(1, 1), point(2, 0.5), point(0, null)] }]
  return {
    range: { from, to, timezone, bucket: bucket === 'auto' ? 'day' : bucket, previous_from: previousFrom, previous_to: from },
    query: { group, group2, split, metric, top: 6, filters: rest },
    totals, previous,
    series: { split, buckets: sampleDays(timezone), groups },
    rows: rowsFor(group, group2), rows_truncated: false, options, routes,
    ...changes,
  }
}

export function emptyUsageResponse(query) {
  const buckets = sampleDays(query.timezone)
  return usageResponse(query, {
    totals: metrics(), previous: metrics(), rows: [], routes: {}, options: Object.fromEntries(Object.keys(options).map(dim => [dim, []])),
    series: { split: '', buckets, groups: [{ value: '__all__', points: buckets.map(() => metrics()) }] },
  })
}

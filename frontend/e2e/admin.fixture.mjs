// Synthetic admin API records. Fields follow the JSON tags in internal/app/models.go,
// route_health.go and ListRequestLogs in store_keys_logs.go.

export const NOW = '2026-12-20T10:30:00.000Z' // 18:30 in Asia/Shanghai
export const list = (...items) => () => ({ body: { items } })
const stamps = { created_at: '2026-12-01T00:00:00Z', updated_at: '2026-12-01T00:00:00Z' }
const capabilityNames = ['chat', 'streaming', 'tools', 'reasoning', 'input_text', 'input_image', 'input_audio', 'output_text', 'output_image']
const everyCapability = value => Object.fromEntries(capabilityNames.map(name => [name, value]))

export const capabilities = (values = {}) => ({
  ...everyCapability('unknown'), chat: 'supported', streaming: 'supported', tools: 'supported', reasoning: 'supported', input_text: 'supported', output_text: 'supported', ...values,
})

export function provider(values = {}) {
  return {
    id: 31, revision: 'provider-initial', name: 'provider-one', protocol: 'openai', base_url: 'https://one.invalid/v1', api_key_masked: 'sk-…one1', note: '主线路', model_owner: '',
    auto_sync: true, status: 'ready', last_sync_at: '2026-12-19T20:00:00Z', next_sync_at: '2026-12-20T20:00:00Z', model_count: 3, route_count: 2, ...stamps, ...values,
  }
}

export function route(values = {}) {
  const own = values.capabilities ?? capabilities()
  return {
    id: 21, revision: 'route-initial', provider_id: 31, provider_name: 'provider-one', provider_protocol: 'openai', provider_status: 'ready', provider_model_id: 41,
    upstream_model: 'upstream-alpha', route_alias: 'route-alpha', enabled: true, available: true, public_visible: true,
    cost_type: 'unknown', pricing: null, capabilities: own, capability_overrides: everyCapability(null),
    upstream_defaults: { capabilities: own, context_window_tokens: 128_000, max_output_tokens: 8192, supported_reasoning_efforts: ['low', 'high'], reasoning_effort_map: null },
    context_window_tokens: 128_000, max_output_tokens: 8192, supported_reasoning_efforts: ['low', 'high'], reasoning_effort_map: { low: 'low', high: 'high' },
    metadata_sources: { ...everyCapability('upstream'), context_window: 'upstream', max_output: 'upstream', reasoning_efforts: 'upstream', reasoning_effort_map: 'upstream' },
    ...stamps, ...values,
  }
}

export const paidRoute = (values = {}) => route({
  cost_type: 'paid', input_price_nano: 2_000_000_000, output_price_nano: 10_000_000_000, pricing: { cached_input_price_nano: 200_000_000 }, ...values,
})

export const group = (values = {}) => ({ id: 51, revision: 'group-initial', name: 'general-chat', enabled: true, public_visible: true, routes: [], ...stamps, ...values })

export function key(values = {}) {
  return {
    id: 11, revision: 'key-initial', name: 'alice', display_prefix: 'sk-gw-abcdef', last4: 'wxyz', enabled: true, permission_mode: 'all', reasoning_policy: { default: { mode: 'follow' } },
    save_content: false, last_used_at: '2026-12-20T09:00:00Z', ...stamps, ...values,
  }
}

export function providerModel(values = {}) {
  return {
    id: 41, provider_id: 31, upstream_model: 'upstream-alpha', source: 'discovered', managed_by_sync: true, missing_streak: 0, metadata: null,
    context_window_tokens: 128_000, max_output_tokens: 8192, supported_reasoning_efforts: ['low', 'high'], reasoning_effort_map: null, capabilities: capabilities(),
    first_seen_at: '2026-12-01T00:00:00Z', last_seen_at: '2026-12-19T20:00:00Z', ...values,
  }
}

export function attempt(values = {}) {
  return { ordinal: 1, route_id: 21, route_alias: 'route-alpha', provider_id: 31, provider_name: 'provider-one', status: 'success', http_status: 200, duration_ms: 1500, ...values }
}

export function attemptReasoning(values = {}) {
  return {
    input_effort: 'high', route_effort: 'high', mapped_effort: 'high', protocol: 'openai', upstream_model: 'upstream-alpha',
    dispatch_state: 'dispatch_attempted', capture_state: 'captured', parameters: { reasoning_effort: 'high' }, ...values,
  }
}

export function requestRow(values = {}) {
  return {
    id: 'req-1', key_name: 'alice', model: 'general-chat', source: 'api', route: 'route-alpha', provider: 'provider-one', success: true, http_status: 200,
    started_at: '2026-12-20T10:00:00Z', duration_ms: 1500, tps_quality: 'unknown', usage_quality: 'real', fallback_count: 0, attempts: [attempt()], final_error: '',
    reasoning: null, endpoint: '/v1/chat/completions', delivery_mode: 'native_stream', stream_outcome: 'complete', ...values,
  }
}

// A reserved request that has not finished: telemetry is stored at the end, so the fields are missing.
export const runningRow = (values = {}) => requestRow({
  state: 'running', success: false, http_status: 0, duration_ms: 0, usage_quality: 'unknown', endpoint: 'unknown', delivery_mode: undefined, stream_outcome: undefined, attempts: [], route: '', provider: '', ...values,
})

export function health(values = {}) {
  return {
    route_id: 21, provider_name: 'provider-one', upstream_model: 'upstream-alpha', enabled: true, catalog_available: true, missing_streak: 0, catalog_reason: '',
    health: 'healthy', checked_at: '2026-12-20T10:00:00Z', last_attempt_at: '2026-12-20T10:00:00Z', ...values,
  }
}

export function alert(values = {}) {
  return {
    id: 1, route_id: 21, provider_name: 'provider-one', upstream_model: 'upstream-alpha', kind: 'attempt_failure', opened_at: '2026-12-20T08:00:00Z', closed_at: null,
    recovered_at: null, close_reason: '', missing_streak: 0, attempts: 20, failures: 15, timeouts: 0, fallback_hidden_failures: 0, ...values,
  }
}

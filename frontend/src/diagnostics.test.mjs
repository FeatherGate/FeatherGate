import assert from 'node:assert/strict'
import test from 'node:test'
import {
  attemptOutcome,
  attemptDeliveryMode,
  diagnosticReason,
  diagnosticSource,
  diagnosticStage,
  deliveryModeLabel,
  finalizedAttempt,
  finishReasonLabel,
  httpStatusLabel,
  normalizeAttempts,
  normalizeDiagnostics,
  normalizePerformance,
  normalizeRequestRecord,
  observedLabel,
  playgroundErrorText,
  requestOutcome,
  safeErrorText,
  timingLabel,
  tpsPresentation,
} from './diagnostics.ts'

test('current safety fallback has an explicit full-response wait label and no generated TPS', () => {
  const marker = 'retried with stream=false and synthesized downstream SSE'
  for (const raw of [{ delivery_mode: 'nonstream_synthesized', tps: 1200 }, { attempts: [{ parameter_changes: [marker] }], tps: 1200 }]) {
    const metrics = normalizePerformance(raw)
    assert.equal(metrics.tps, null)
    assert.equal(timingLabel(metrics.delivery_mode), '完整结果等待')
    assert.match(deliveryModeLabel(metrics.delivery_mode), /流式失败后转非流式/)
    assert.match(tpsPresentation(metrics).description, /不是实时流式/)
  }
  const current = normalizeAttempts([{ diagnostics: { version: 1, stream: { delivery_mode: 'nonstream_synthesized' } } }])[0]
  const historical = normalizeAttempts([{ parameter_changes: [marker] }])[0]
  assert.equal(attemptDeliveryMode(current), 'nonstream_synthesized')
  assert.equal(attemptDeliveryMode(historical), 'nonstream_synthesized')
  assert.equal(timingLabel('native_stream'), 'TTFT（首有效输出）')
})

test('a failed safety fallback never claims a complete answer was sent', () => {
  const failed = normalizeRequestRecord({ success: false, http_status: 429, delivery_mode: 'nonstream_synthesized', tps: 1200, tps_quality: 'real', diagnostics: { version: 1, request_outcome: 'failed', stream: { delivery_mode: 'nonstream_synthesized', completion_forwarded: false } } })
  assert.equal(failed.success, false)
  assert.equal(failed.tps, null)
  assert.match(tpsPresentation(failed).description, /已尝试非流式保底/)
  assert.match(tpsPresentation(failed).description, /成功时/)
  assert.doesNotMatch(tpsPresentation(failed).description, /已等待完整|已发送完整|已返回完整/)
})

// Run with Node 24+: node --test src/diagnostics.test.mjs
test('both close outcomes stay neutral regardless of the legacy success flag', () => {
  for (const success of [true, false]) {
    assert.equal(requestOutcome(success, normalizeDiagnostics({ version: 1, request_outcome: 'downstream_closed' })).tone, 'neutral')
    assert.equal(requestOutcome(success, normalizeDiagnostics({ version: 1, request_outcome: 'completed_then_closed' })).tone, 'neutral')
  }
})

test('historical results keep their old success flag and explicit outcomes override it', () => {
  assert.equal(requestOutcome(true).label, '成功')
  assert.equal(requestOutcome(false).label, '失败')
  assert.equal(requestOutcome(true, normalizeDiagnostics({ version: 1, request_outcome: 'failed', error_code: 'upstream_missing_terminal' })).tone, 'failed')
})

test('HTTP is separate from outcome and zero or unavailable status is not HTTP 0', () => {
  assert.equal(httpStatusLabel(200), 'HTTP 200')
  assert.equal(httpStatusLabel(0), '未发送 / 未记录')
  assert.equal(httpStatusLabel(null), '未发送 / 未记录')
  assert.equal(httpStatusLabel(NaN), '未发送 / 未记录')
})

test('absent or unsupported diagnostics do not invent evidence', () => {
  assert.equal(normalizeDiagnostics(undefined), undefined)
  assert.equal(normalizeDiagnostics({ version: 2 }), undefined)
})

test('only one explicitly finalized attempt can supply final upstream HTTP', () => {
  const failedAttempt = { ordinal: 1, route_alias: 'first', status: 'failed', http_status: 429, diagnostics: { version: 1, error_code: 'upstream_rate_limited' } }
  const finalSuccess = { ordinal: 2, route_alias: 'second', status: 'success', http_status: 200, diagnostics: { version: 1, request_outcome: 'success' } }
  const unmarkedLater = { ordinal: 3, route_alias: 'not-final', status: 'success', http_status: 201 }
  assert.equal(finalizedAttempt(normalizeAttempts([failedAttempt, finalSuccess, unmarkedLater]))?.ordinal, 2)
  assert.equal(finalizedAttempt(normalizeAttempts([failedAttempt, unmarkedLater])), undefined)
  assert.equal(finalizedAttempt(normalizeAttempts([finalSuccess, { ...finalSuccess, ordinal: 3 }])), undefined)
  assert.equal(normalizeRequestRecord({ success: false, http_status: 200, attempts: [finalSuccess] }).diagnostics, undefined)
})

test('confirmed disconnects are neutral but generic write errors remain failures', () => {
  const closed = normalizeRequestRecord({ success: true, http_status: 200, diagnostics: { version: 1, request_outcome: 'completed_then_closed' } })
  assert.equal(requestOutcome(closed.success, closed.diagnostics).tone, 'neutral')
  const attempt = normalizeAttempts([{ status: 'failed', diagnostics: { version: 1, error_source: 'downstream', error_code: 'downstream_write_failed' } }])[0]
  assert.equal(attemptOutcome(attempt).tone, 'failed')
  const priorFailure = normalizeAttempts([{ status: 'failed', diagnostics: { version: 1, error_code: 'upstream_rate_limited', request_outcome: 'downstream_closed' } }])[0]
  assert.equal(attemptOutcome(priorFailure).tone, 'failed')
  assert.equal(requestOutcome(false, normalizeDiagnostics({ version: 1, request_outcome: 'completed_then_closed' })).label, '完成信号后下游断开')
})

test('choice, usage, terminal and forwarding observations stay independent', () => {
  const evidence = normalizeDiagnostics({
    version: 1,
    stream: {
      finish_reasons: { '0': 'stop', '1': 'tool_calls', '2': 42 },
      expected_choices: 2,
      all_choices_finished: true,
      usage_received: false,
      terminal_received: true,
      completion_forwarded: false,
    },
  })?.stream
  assert.deepEqual(evidence?.finish_reasons, { '0': 'stop', '1': 'tool_calls' })
  assert.equal(evidence?.usage_received, false)
  assert.equal(evidence?.completion_forwarded, false)
  assert.equal(observedLabel(evidence?.terminal_received), '是')
  assert.equal(observedLabel(undefined), '未记录')
  assert.equal(normalizeDiagnostics({ version: 1, stream: {} })?.stream?.usage_received, undefined)
})

test('known phases and errors have Chinese explanations and unknown codes have a fallback', () => {
  assert.equal(diagnosticStage('response_body'), '读取响应正文')
  assert.equal(diagnosticStage('decode'), '解析上游响应')
  assert.equal(diagnosticSource('downstream'), '下游客户端')
  assert.ok(diagnosticReason('upstream_missing_terminal').includes('结束标记'))
  assert.ok(diagnosticReason('future_error').includes('尚无中文解释'))
  assert.ok(finishReasonLabel('tool_calls').includes('工具调用'))
})

test('error page markup is summarized and supplemental text is bounded', () => {
  assert.equal(safeErrorText('<html><title>502</title></html>'), '服务端返回了 HTML 错误页面，正文未展示。')
  assert.ok(safeErrorText('x'.repeat(1000)).length < 1000)
})

test('CPA error details survive both request and attempt normalization', () => {
  const message = 'auth_unavailable: no auth available (providers=antigravity, model=claude-opus-5-5-high)'
  const diagnostics = { version: 1, error_code: 'upstream_http_error', error_source: 'upstream', request_outcome: 'failed', provider_error_message: message }
  const normalized = normalizeDiagnostics(diagnostics)
  const attempt = normalizeAttempts([{ status: 'failed', http_status: 503, diagnostics }])[0]
  assert.equal(attempt.diagnostics.provider_error_message, message)
  assert.equal(normalizeRequestRecord({ diagnostics }).diagnostics.provider_error_message, message)
  assert.equal(playgroundErrorText('all_routes_failed', normalized, attempt.upstream_status), `HTTP 503 · ${message}`)
})

test('historical and malformed provider messages do not fabricate an upstream cause', () => {
  assert.equal(normalizeDiagnostics({ version: 1 }).provider_error_message, undefined)
  for (const value of [{ message: 'nested' }, ['message'], 123, '   ']) {
    assert.equal(normalizeDiagnostics({ version: 1, provider_error_message: value }).provider_error_message, undefined)
  }
  assert.ok(playgroundErrorText('all_routes_failed').includes('路由尝试详情'))
  assert.equal(playgroundErrorText('downstream_closed', { version: 1, request_outcome: 'downstream_closed', error_source: 'downstream', provider_error_message: 'previous route error' }, 503), 'downstream_closed')
  assert.equal(playgroundErrorText('request_build_failed', { version: 1, request_outcome: 'failed', error_source: 'gateway', provider_error_message: 'previous route error' }, 503), 'request_build_failed')
})

test('provider details remain bounded plain text and invalid HTTP status stays absent', () => {
  assert.ok(normalizeDiagnostics({ version: 1, provider_error_message: 'x'.repeat(2000) }).provider_error_message.length <= 701)
  assert.equal(normalizeDiagnostics({ version: 1, provider_error_message: '<html>private error page</html>' }).provider_error_message, '服务端返回了 HTML 错误页面，正文未展示。')
  const diagnostics = normalizeDiagnostics({ version: 1, request_outcome: 'failed', error_source: 'upstream', provider_error_message: 'model unavailable\u0000' })
  assert.equal(playgroundErrorText('all_routes_failed', diagnostics, 0), 'model unavailable')
})

test('image output and request validation errors have clear Chinese explanations', () => {
  for (const code of ['no_compatible_routes', 'unsupported_output_modality', 'unsupported_parameter', 'invalid_parameter', 'invalid_request', 'request_too_large']) {
    assert.notEqual(playgroundErrorText(code), code)
    assert.equal(playgroundErrorText(code), diagnosticReason(code))
  }
  assert.ok(playgroundErrorText('unsupported_output_modality').includes('图片输出'))
})

test('historical nonstream synthesis suppresses raw TPS even before server projection', () => {
  const marker = 'retried with stream=false and synthesized downstream SSE'
  const raw = { tps: 9000, tps_quality: 'real', attempts: [{ parameter_changes: [marker] }] }
  const normalized = normalizeRequestRecord(raw)
  assert.equal(normalized.tps, null)
  assert.equal(normalized.tps_quality, 'unknown')
  assert.equal(normalized.delivery_mode, 'nonstream_synthesized')
  assert.equal(normalized.tps_basis, 'unknown')
  assert.equal(tpsPresentation(normalized).value, '—')
  assert.match(tpsPresentation(normalized).description, /无法测量生成 TPS/)
  assert.equal(normalizePerformance({ tps: 9000, tps_quality: 'real', delivery_mode: 'nonstream_synthesized' }).tps, null)
  // A freeform error is not authoritative evidence of delivery mode.
  assert.equal(normalizePerformance({ tps: 12, attempts: [{ safe_error: marker }] }).delivery_mode, 'unknown')
})

test('timings, token counts and rates reject negative, nonfinite and coerced values', () => {
  for (const invalid of [-1, NaN, Infinity, -Infinity, '12', null]) {
    const normalized = normalizeRequestRecord({ tps: invalid, tps_quality: 'real', ttft_ms: invalid, input_tokens: invalid, output_tokens: invalid })
    assert.equal(normalized.tps, null)
    assert.equal(normalized.tps_quality, 'unknown')
    assert.equal(normalized.ttft_ms, null)
    assert.equal(normalized.input_tokens, null)
    assert.equal(normalized.output_tokens, null)
    assert.equal(normalizeAttempts([{ ttft_ms: invalid }])[0].ttft_ms, null)
    const stream = normalizeDiagnostics({ version: 1, stream: { timing_version: 1, headers_ms: invalid, first_event_ms: invalid, output_first_ms: invalid, output_last_ms: invalid, output_events: invalid, reasoning_observed: invalid } }).stream
    for (const key of ['headers_ms', 'first_event_ms', 'output_first_ms', 'output_last_ms', 'output_events', 'reasoning_observed']) assert.equal(stream[key], undefined)
  }
  const stream = normalizeDiagnostics({ version: 1, stream: { timing_version: 1, headers_ms: 0, first_event_ms: 40, output_first_ms: 100, output_last_ms: 300, output_events: 2, reasoning_observed: true } }).stream
  assert.equal(stream.headers_ms, 0)
  assert.equal(stream.first_event_ms, 40)
  assert.equal(stream.output_first_ms, 100)
  assert.equal(stream.output_last_ms, 300)
  assert.equal(stream.output_events, 2)
  assert.equal(stream.reasoning_observed, true)
  assert.equal(normalizeDiagnostics({ version: 1, stream: {} }).stream.headers_ms, undefined)
  assert.equal(normalizeDiagnostics({ version: 1, stream: { timing_version: 2 } }).stream.timing_version, undefined)
})

test('arrival TPS is approximate and single output bursts stay unmeasurable', () => {
  const native = normalizePerformance({ delivery_mode: 'native_stream', tps_basis: 'output_arrival', tps: 42.125, tps_quality: 'approximate' })
  assert.equal(tpsPresentation(native).label, 'TPS 近似')
  assert.equal(tpsPresentation(native).value, '42.13 tokens/s')
  assert.match(tpsPresentation(native).description, /网关收到首末有效输出/)
  assert.match(tpsPresentation(native).description, /推理与工具/)
  assert.equal(normalizePerformance({ ...native, tps_quality: 'real' }).tps_quality, 'approximate')
  assert.equal(tpsPresentation({ ...native, tps_quality: 'estimated' }).label, 'TPS 近似（Token 估算）')
  const burst = normalizeRequestRecord({ delivery_mode: 'native_stream', tps_basis: 'output_arrival', tps_quality: 'unknown', diagnostics: { version: 1, stream: { timing_version: 1, output_events: 1, output_first_ms: 100, output_last_ms: 100 } } })
  assert.equal(tpsPresentation(burst).label, 'TPS 不可测')
  assert.equal(tpsPresentation(burst).value, '—')
  assert.match(tpsPresentation(burst).description, /仅一个输出块/)
})

test('legacy and explicit nonstream rates have distinct explanations and unknown stays unknown', () => {
  const historical = normalizePerformance({ delivery_mode: 'legacy_stream', tps_basis: 'legacy', tps: 20, tps_quality: 'real' })
  assert.equal(historical.tps_quality, 'approximate')
  assert.equal(tpsPresentation(historical).label, 'TPS 历史估算')
  assert.equal(tpsPresentation(historical).value, '20.00 tokens/s')
  assert.equal(deliveryModeLabel(historical.delivery_mode), '历史流式')
  assert.equal(deliveryModeLabel('nonstream_synthesized'), '流式失败后转非流式（保底）')
  assert.equal(deliveryModeLabel('unknown', true), '非流式')
  assert.equal(tpsPresentation(normalizePerformance({ tps: 20, tps_quality: 'approximate' }), true).label, 'TPS 全程平均（近似）')
  assert.equal(tpsPresentation(normalizePerformance({ tps: 20, tps_quality: 'unknown' }), true).label, 'TPS 未记录')
  assert.equal(tpsPresentation(normalizePerformance({ tps: 20, tps_quality: 'unknown' }), true).value, '—')
  const unknown = normalizePerformance({ delivery_mode: 'future', tps_basis: 'future', tps_quality: 'future' })
  assert.equal(unknown.delivery_mode, 'unknown')
  assert.equal(unknown.tps_basis, 'unknown')
  assert.equal(unknown.tps_quality, 'unknown')
  assert.equal(tpsPresentation(unknown).label, 'TPS 口径未记录')
})

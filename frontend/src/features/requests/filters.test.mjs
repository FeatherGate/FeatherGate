import assert from 'node:assert/strict'
import test from 'node:test'
import { filtersFromHash, inputTime, requestHash, requestQuery } from './filters.ts'

const first = { limit: '30', offset: '0' }
const query = (filters, page = 1) => Object.fromEntries(requestQuery(filters, page, 30))
const linked = params => filtersFromHash(`#/requests?${new URLSearchParams(params)}`)

test('historical names, telemetry and exact bounds survive paging and sharing without content', () => {
  const params = {
    from: '2026-12-20T00:10:09+08:00', to: '2026-12-20T16:00:00.123Z', end_exclusive: 'true',
    key_name: 'a+b ?=中&', route_alias: '__none__', provider_name: '__none__', model: 'chat=3', source: 'api',
    endpoint: '/v1/audio/transcriptions', effort: 'unspecified', cost_type: 'none', delivery: 'unknown',
    stream_outcome: 'none', failure_kind: 'timeout_idle', outcome: 'failure',
  }
  const filters = linked({ ...params, q: 'synthetic search', prompt: 'synthetic prompt', response: 'synthetic answer' })
  assert.deepEqual(query(filters, 3), { ...first, offset: '60', ...params })
  const hash = requestHash(requestQuery(filters, 3, 30))
  assert.deepEqual(Object.fromEntries(new URLSearchParams(hash.split('?')[1])), params)
  assert.deepEqual(query(filtersFromHash(hash)), { ...first, ...params })
})

test('Shanghai datetime inputs retain linked seconds, milliseconds and the other bound when edited', () => {
  const filters = linked({ from: '2026-12-20T16:00:02Z', to: '2026-12-21T16:00:59.004Z', end_exclusive: 'true' })
  assert.equal(inputTime(filters.from), '2026-12-21T00:00:02')
  assert.equal(inputTime(filters.to), '2026-12-22T00:00:59.004')
  assert.deepEqual(query(filtersFromHash('#/requests?from=2026-12-20T16:00:02+08:00')), { ...first, from: '2026-12-20T16:00:02+08:00' })
  filters.from = '2026-12-21T08:30:01.007'
  assert.deepEqual(query(filters), { ...first, from: '2026-12-21T00:30:01.007Z', to: '2026-12-21T16:00:59.004Z', end_exclusive: 'true' })
  filters.to = ''
  assert.deepEqual(query(filters), { ...first, from: '2026-12-21T00:30:01.007Z' })
  assert.deepEqual(query(linked({ from: '2026-12-20T08:00', to: '2026-12-20T09:30' })), {
    ...first, from: '2026-12-20T00:00:00.000Z', to: '2026-12-20T01:30:00.000Z',
  })
})

test('legacy IDs and inclusive end still work alongside independent name filters', () => {
  const params = {
    key_id: '11', group_id: '51', route_id: '21', provider_id: '31', key_name: 'old', provider_name: 'deleted',
    route_alias: 'retired', fallback: 'false', http_status: '429', to: '2026-12-20T10:30:59.999Z',
  }
  assert.deepEqual(query(linked({ ...params, status: 'failed' })), { ...first, ...params, success: 'false' })
  assert.deepEqual(query(linked({ ...params, status: 'success' })), { ...first, ...params, success: 'true' })
  assert.equal(requestHash(requestQuery(filtersFromHash('#/requests'), 1, 30)), '#/requests')
})

test('exact outcomes are distinct from success flags, including when an old status is also present', () => {
  for (const outcome of ['success', 'failure', 'running', 'interrupted']) {
    const filters = linked({ outcome, status: 'failed', success: 'false' })
    assert.deepEqual(query(filters), { ...first, outcome })
    assert.deepEqual(query(filtersFromHash(requestHash(requestQuery(filters, 1, 30)))), { ...first, outcome })
  }
  for (const success of ['false', 'true']) assert.deepEqual(query(linked({ success })), { ...first, success })
})

test('impossible date inputs fail before the request can be made', () => {
  for (const from of ['0001-01-01T00:00:00Z', '20266-12-20T08:00', 'invalid', '2026-13-20T08:00', '2026-02-30T08:00', '2026-02-30T08:00:00Z']) {
    assert.throws(() => query(linked({ from })), /Invalid time value/)
  }
})

test('invalid IDs and HTTP codes are rejected before an unfiltered request can be sent', () => {
  for (const name of ['key_id', 'route_id', 'group_id', 'provider_id']) {
    for (const id of ['0', '-5', '3.5', 'abc', '9223372036854775808']) {
      assert.throws(() => query(linked({ [name]: id })), /正整数 ID/)
    }
  }
  for (const http_status of ['0', 'abc', '99', '600', '4.2', '429abc']) {
    assert.throws(() => query(linked({ http_status })), /HTTP 状态/)
  }
  assert.deepEqual(query(linked({ http_status: ' 429 ', route_id: ' 0021 ', key_id: '9223372036854775807' })), {
    ...first, http_status: '429', route_id: '21', key_id: '9223372036854775807',
  })
})

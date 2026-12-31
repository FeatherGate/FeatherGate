import assert from 'node:assert/strict'
import test from 'node:test'
import { normalizeRequestRecord } from '../../diagnostics.ts'
import { language } from '../../i18n/core.ts'
import { compilePage } from '../../test/setup.mjs'
import { requestCost } from './cost.ts'

const cost = cost_nano => requestCost(normalizeRequestRecord({ cost_nano }))

test('request rows trim dollars while the title and detail retain at least eight decimals', () => {
  assert.deepEqual(cost(0), { text: '$0', title: '$0.00000000' })
  assert.deepEqual(cost(4_200_000), { text: '$0.0042', title: '$0.00420000' })
  assert.deepEqual(cost(1_500_000_000), { text: '$1.5', title: '$1.50000000' })
  assert.deepEqual(cost(10_000_000_000), { text: '$10', title: '$10.00000000' })
})

test('request costs preserve the last nano through the safe integer limit', () => {
  for (let n = 1; n <= 9; n++) {
    const text = `$0.00000000${n}`
    assert.deepEqual(cost(n), { text, title: text })
  }
  assert.deepEqual(cost(10), { text: '$0.00000001', title: '$0.00000001' })
  assert.deepEqual(cost(4_200_001), { text: '$0.004200001', title: '$0.004200001' })
  assert.deepEqual(cost(Number.MAX_SAFE_INTEGER), { text: '$9007199.254740991', title: '$9007199.254740991' })
})

test('unpriced, malformed and unsafe amounts stay unknown in the selected language', () => {
  for (const cost_nano of [undefined, null, '0', false, -1, 0.5, Infinity, NaN, Number.MAX_SAFE_INTEGER + 1]) {
    const record = normalizeRequestRecord({ cost_nano })
    assert.equal(record.cost, null)
    assert.equal(record.cost_quality, 'unknown')
    assert.deepEqual(requestCost(record), { text: '未知' })
  }
  const before = language.value
  try {
    language.value = 'en'
    assert.deepEqual(cost(null), { text: 'Unknown' })
  } finally {
    language.value = before
  }
})

test('unfinished requests never show a provisional amount or a price status', () => {
  for (const state of ['running', 'interrupted']) {
    for (const cost_nano of [null, 0, 1]) {
      assert.deepEqual(requestCost(normalizeRequestRecord({ state, cost_nano })), { text: '—' })
    }
  }
})

test('the detail keeps its existing dollar precision and shows a ninth decimal when needed', async () => {
  const view = await compilePage('./features/requests/RequestDetail.vue', undefined, false)
  for (const [cost_nano, expected] of [[4_200_000, '$0.00420000'], [1, '$0.000000001'], [0, '$0.00000000'], [null, '未知']]) {
    const request = normalizeRequestRecord({ cost_nano, started_at: 1 })
    const { facts } = view.setup({ request }, { expose() {} })
    assert.equal(facts.value.find(([name]) => name === '费用')[1], expected)
  }
})

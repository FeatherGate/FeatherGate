import assert from 'node:assert/strict'
import test from 'node:test'
import { exactUSD, formatCompact, formatMoney, formatRatio } from './format.ts'

test('compact numbers keep three significant digits and change unit after rounding', () => {
  const cases = [[0, '0'], [999, '999'], [999.4, '999.4'], [1000, '1K'], [1234, '1.23K'], [45_600, '45.6K'], [100_000, '100K'], [999_499, '999K'],
    [999_999, '1M'], [1_500_000, '1.5M'], [200_000_000, '200M'], [2_000_000_000, '2B'], [-1500, '-1.5K'], [null, '—'], [undefined, '—'], [NaN, '—']]
  for (const [value, text] of cases) assert.equal(formatCompact(value), text, String(value))
})

test('money distinguishes free from unknown and never rounds a small cost to zero', () => {
  const cases = [[0, '$0'], [1, '$0.000000001'], [4_200_000, '$0.0042'], [12_345_678, '$0.012'], [1_500_000_000, '$1.50'], [123_456_000_000, '$123'],
    [1_234_567_000_000, '$1,235'], [-2_000_000_000, '-$2.00'], [null, '—'], [undefined, '—']]
  for (const [value, text] of cases) assert.equal(formatMoney(value), text, String(value))
})

test('exact amounts keep every stored digit', () => {
  const cases = [[0, '0'], [1, '0.000000001'], [1_000_000_000, '1'], [10_000_000_000, '10'], [100_000_000_000, '100'], [1_234_500_000, '1.2345'], [-4_200_000, '-0.0042'], [null, ''], [1.5, '']]
  for (const [value, text] of cases) assert.equal(exactUSD(value), text, String(value))
})

test('ratios are always scaled, and a missing one is not zero', () => {
  assert.deepEqual([0, 0.05, 1, 1.5, null].map(formatRatio), ['0.0%', '5.0%', '100.0%', '150.0%', '—'])
})

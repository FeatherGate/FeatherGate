// Compare JSON field names, not the illustrative numbers in the browser scenarios.
// Generate the reference responses with TestUsageHTTPContract (docs/usage-api.md).
import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import { resolve } from 'node:path'
import { emptyUsageResponse, NOW, usageResponse } from '../frontend/e2e/usage.fixture.mjs'

const dir = process.argv[2] ?? 'build/usage'
const read = async name => JSON.parse(await readFile(resolve(dir, name + '.json'), 'utf8'))
const mixed = await read('mixed')
const empty = await read('empty')
const query = { from: '2026-11-20T16:00:00.000Z', to: NOW, bucket: 'auto', group: 'route', metric: 'cost' }
const mock = usageResponse(query)
const keys = obj => Object.keys(obj).sort()
function fields(path, actual, expected) {
  assert.deepEqual(keys(actual), keys(expected), path)
}

fields('response', mock, mixed)
fields('range', mock.range, mixed.range)
assert.equal(mock.range.bucket, mixed.range.bucket)
for (const field of ['from', 'to', 'previous_from', 'previous_to']) {
  assert.equal(Date.parse(mock.range[field]), Date.parse(mixed.range[field]), field)
}
assert.deepEqual(mock.query, mixed.query)
const blank = emptyUsageResponse(query)
assert.deepEqual(blank.totals, empty.totals)
assert.deepEqual(blank.previous, empty.previous)
assert.deepEqual(blank.options, empty.options)
assert.deepEqual(blank.rows, empty.rows)
assert.deepEqual(blank.series.groups[0].points[0], empty.series.groups[0].points[0])
fields('totals', mock.totals, mixed.totals)
fields('totals.cost_breakdown', mock.totals.cost_breakdown, mixed.totals.cost_breakdown)
fields('previous', mock.previous, mixed.previous)
fields('series', mock.series, mixed.series)
fields('bucket', mock.series.buckets[0], mixed.series.buckets[0])
fields('group', mock.series.groups[0], mixed.series.groups[0])
fields('point', mock.series.groups[0].points[0], mixed.series.groups[0].points[0])
fields('options', mock.options, mixed.options)
for (const hasID of [true, false]) {
  const pick = v => v.options.key.find(option => Object.hasOwn(option, 'id') === hasID)
  fields('option with id=' + hasID, pick(mock), pick(mixed))
}
for (const hasPrevious of [true, false]) {
  const pick = v => v.rows.find(row => Object.hasOwn(row, 'previous') === hasPrevious)
  fields('row with previous=' + hasPrevious, pick(mock), pick(mixed))
}
fields('route prices', Object.values(mock.routes)[0], Object.values(mixed.routes)[0])
console.log('Usage fixtures match the Go response fields and empty metrics.')

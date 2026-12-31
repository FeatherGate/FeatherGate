import assert from 'node:assert/strict'
import test from 'node:test'
import { setTimeZone } from '../../i18n/time.ts'
import { axisTicks, bucketLabel, chartLayout } from './chart.ts'
import { costComposition } from './composition.ts'
import { cacheSavingsRate, describeChange, relativeChange } from './metrics.ts'
import { sortRows, usageColumns, usageCSV } from './table.ts'
import { chooseRange, drillInto, readView, requestsHref, usageQuery, viewHash, viewRange } from './view.ts'

const NOW = Date.parse('2026-12-20T16:30:00Z') // 00:30 on the 21st in Asia/Shanghai
const day = 86_400_000

test('default ranges use Shanghai calendar days, also just after midnight there', () => {
  const range = (key, extra) => viewRange({ range: key, from: '', to: '', ...extra }, NOW).map(ms => new Date(ms).toISOString())
  assert.deepEqual(range('today'), ['2026-12-20T16:00:00.000Z', '2026-12-20T16:30:00.000Z'])
  assert.deepEqual(range('7d'), ['2026-12-14T16:00:00.000Z', '2026-12-20T16:30:00.000Z'])
  assert.deepEqual(range('custom', { from: '2026-12-01', to: '2026-12-02' }), ['2026-11-30T16:00:00.000Z', '2026-12-02T16:00:00.000Z'])
  assert.throws(() => range('custom', { from: '2026-12-10', to: '2026-12-01' }))
  assert.throws(() => range('custom', { from: '2026-02-30', to: '2026-03-03' }))
  assert.deepEqual(range('custom', { from: '2026-12-21', to: '2026-12-21' }), range('today'))
  assert.deepEqual(viewRange({ range: 'today' }, NOW - 1_800_000), [NOW - 1_800_000, NOW - 1_800_000 + 1])
  assert.deepEqual(chooseRange(readView('#/usage?range=7d'), 'custom', NOW), { range: 'custom', from: '2026-12-15', to: '2026-12-21' })
})

test('calendar days follow both New York clock changes, while 24h always rolls', t => {
  t.after(() => setTimeZone('gateway'))
  assert.equal(setTimeZone('America/New_York'), true)
  const query = (params, now = NOW) => usageQuery(readView('#/usage?range=' + params), now)
  for (const [date, start, end] of [
    ['2026-03-08', '2026-03-08T05:00:00.000Z', '2026-03-09T04:00:00.000Z'],
    ['2026-11-01', '2026-11-01T04:00:00.000Z', '2026-11-02T05:00:00.000Z'],
  ]) {
    const custom = query(`custom&from=${date}&to=${date}`)
    assert.equal(custom.get('timezone'), 'America/New_York')
    assert.equal(custom.has('all_time'), false)
    assert.deepEqual([custom.get('from'), custom.get('to')], [start, end])
    const now = Date.parse(end) - 1
    assert.equal(query('today', now).get('from'), start)
    assert.equal(Date.parse(query('24h', now).get('from')), now - day)
    assert.equal(query('7d', now).get('from'), new Date(Date.parse(start) - 6 * day).toISOString())
  }
  const autumn = Date.parse('2026-11-04T10:00:00Z')
  assert.equal(query('7d', autumn).get('from'), '2026-10-29T04:00:00.000Z')
  assert.equal(query('30d', autumn).get('from'), '2026-10-06T04:00:00.000Z')
  assert.equal(query('90d', autumn).get('from'), '2026-08-07T04:00:00.000Z')
  assert.equal(query('all').get('all_time'), 'true')
  assert.equal(query('all').get('from'), '2020-01-01T05:00:00.000Z')
})

test('a fixed offset keeps calendar dates in presets, queries and chart labels', t => {
  t.after(() => setTimeZone('gateway'))
  assert.equal(setTimeZone('+05:45'), true)
  const view = readView('#/usage?range=today')
  const now = Date.parse('2026-12-20T18:22:00Z')
  assert.deepEqual(chooseRange(view, 'custom', now), { range: 'custom', from: '2026-12-21', to: '2026-12-21' })
  const query = new URLSearchParams(usageQuery(view, now).toString())
  assert.equal(query.get('timezone'), '+05:45')
  assert.equal(query.get('from'), '2026-12-20T18:15:00.000Z')
  assert.equal(bucketLabel(query.get('from'), 'day'), '12-21')
  assert.equal(bucketLabel(query.get('from'), 'week', true), '12-21 起一周')
  assert.equal(bucketLabel(query.get('from'), 'hour'), '00:00')
})

test('hourly labels disambiguate both sides of a two-hour change without adjacent points', t => {
  t.after(() => setTimeZone('gateway'))
  assert.ok(setTimeZone('Antarctica/Troll'))
  assert.equal(bucketLabel('2026-10-24T23:00:00Z', 'hour'), '01:00 UTC+2')
  assert.equal(bucketLabel('2026-10-25T01:00:00Z', 'hour'), '01:00 UTC')
  assert.equal(bucketLabel('2026-10-25T02:00:00Z', 'hour', true), '10-25 02:00 UTC')
  assert.equal(bucketLabel('2026-10-25T03:00:00Z', 'hour', true), '10-25 03:00')
})

test('a skipped date cannot be selected but the preceding day is still complete', t => {
  t.after(() => setTimeZone('gateway'))
  assert.equal(setTimeZone('Pacific/Apia'), true)
  const range = date => viewRange({ range: 'custom', from: date, to: date }, NOW)
  assert.throws(() => range('2011-12-30'))
  assert.deepEqual(range('2011-12-29'), [Date.parse('2011-12-29T10:00:00Z'), Date.parse('2011-12-30T10:00:00Z')])
})

test('a view survives its link, and only differences from the default are written', () => {
  assert.equal(viewHash(readView('#/usage')), '#/usage')
  const view = { ...readView('#/usage'), range: 'custom', from: '2026-12-01', to: '2026-12-02', metric: 'tokens', split: 'source', group: 'key', group2: 'model', sort: 'cost', desc: false, filters: { model: 'a&b=c 中' } }
  assert.deepEqual(readView(viewHash(view)), view)
  // Dates left over from a custom range do not leak into other links.
  assert.equal(viewHash({ ...view, range: '7d' }).includes('2026-12'), false)
  const invalid = readView('#/usage?range=1y&metric=toString&group=nope&group2=route&split=x&bucket=minute')
  assert.equal(viewHash(invalid), '#/usage')
})

test('drilling fills in the row, picks a free grouping and drops a split that became constant', () => {
  const view = { ...readView('#/usage?group=key&group2=model&split=model'), filters: { route: 'r' } }
  assert.deepEqual(drillInto(view, { group: 'k', group2: 'm' }), { filters: { route: 'r', key: 'k', model: 'm' }, group: 'provider', group2: '', split: '' })
})

test('request links carry the response window, historical names and all dimensions', () => {
  const filters = {
    key: 'Playground', provider: '__none__', model: 'm&1', source: 'api', cost_type: 'paid', outcome: 'running',
    delivery: 'native_stream', effort: 'high', endpoint: '/v1/responses', failure_kind: 'none',
  }
  const view = { ...readView('#/usage?group=route&group2=stream_outcome'), filters }
  const range = { from: '2026-12-20T17:00:00.001+08:00', to: '2026-12-20T10:30:12.678Z' }
  const href = requestsHref(view, range, { group: 'retired name', group2: 'complete' })
  assert.deepEqual(Object.fromEntries(new URLSearchParams(href.split('?')[1])), {
    ...range, end_exclusive: 'true', distinct_names: 'true', key_name: 'Playground', provider_name: '__none__', route_alias: 'retired name',
    model: 'm&1', source: 'api', cost_type: 'paid', outcome: 'running', delivery: 'native_stream', effort: 'high',
    endpoint: '/v1/responses', failure_kind: 'none', stream_outcome: 'complete',
  })
})

test('changes need a comparable previous value', () => {
  assert.deepEqual([[1, null], [1, 0], [null, 1]].map(pair => relativeChange(...pair)), [null, null, null])
  assert.deepEqual([0.00049, 0.012, -0.5, 20].map(change => describeChange(change).text), ['持平', '↑ 1.2%', '↓ 50%', '↑ >999%'])
})

const point = values => ({ requests: 0, cost_nano: null, success_rate: null, ...values })
const series = (...groups) => ({ split: '', buckets: groups[0].points.map((_, index) => ({ start: new Date(NOW + index * day).toISOString() })), groups })

test('axis steps are round and cover the peak', () => {
  assert.deepEqual(axisTicks(0), [0, 1])
  for (const peak of [0.0042, 1, 7, 99, 101, 1_234_567]) {
    const ticks = axisTicks(peak)
    assert.ok(ticks.at(-1) >= peak && ticks.length >= 3 && ticks.length <= 6, `${peak}: ${ticks}`)
  }
})

test('stacked bars add up and a line restarts after a missing bucket', () => {
  const input = { bucket: 'day', split: '', width: 800 }
  const stacked = chartLayout({ ...input, metric: 'requests', series: series({ value: 'a', points: [point({ requests: 1 })] }, { value: 'b', points: [point({ requests: 3 })] }) })
  assert.deepEqual(stacked.totals, [4])
  const [lower, upper] = stacked.bars
  assert.ok(Math.abs(upper.y + upper.height - lower.y) < 1e-6)
  const rate = chartLayout({ ...input, metric: 'success_rate', series: series({ value: 'a', points: [0.9, 0.8, null, 0.7].map(success_rate => point({ success_rate })) }) })
  assert.equal(rate.lines[0].path.replace(/[^A-Z]/g, ''), 'MLM')
  assert.equal(rate.lines[0].dots.length, 3)
  assert.equal(chartLayout({ ...input, metric: 'cost', series: series({ value: 'a', points: [point({})] }) }).empty, true)
})

test('sorting keeps missing values last by default and equal rows in server order', () => {
  const rows = [{ group: 'none', cost_nano: null }, { group: 'a', cost_nano: 1 }, { group: 'none2', cost_nano: null }, { group: 'b', cost_nano: 2 }]
  const order = hash => sortRows(rows, readView(hash), usageColumns('cost', 'route')).map(row => row.group)
  assert.deepEqual(order('#/usage'), ['b', 'a', 'none', 'none2'])
  assert.deepEqual(order('#/usage?sort=cost&desc=0'), ['none', 'none2', 'a', 'b'])
})

test('only ambiguous legacy filters keep the old aggregate for ordinary and tilde-prefixed names', () => {
  for (const name of ['route', 'provider']) {
    const old = readView('#/usage?f.' + name + '=__none__')
    assert.equal(old.legacyNames, true)
    assert.equal(usageQuery(old, NOW).has('distinct_names'), false)
    assert.deepEqual(readView(viewHash(old)), old)
    const current = readView(viewHash(old) + '&distinct_names=true')
    assert.equal(current.legacyNames, false)
    assert.equal(usageQuery(current, NOW).get('distinct_names'), 'true')
    assert.deepEqual(readView(viewHash(current)), current)
  }
})

test('reserved route names survive sharing, filtering and CSV without changing model names', () => {
  const old = readView('#/usage?f.route=~__none__&f.provider=~~__none__&f.model=~__none__')
  assert.deepEqual(old.filters, { route: '~~__none__', provider: '~~~__none__', model: '~__none__' })
  assert.deepEqual(readView(viewHash(old)), old)
  const link = requestsHref(old, { from: '2026-01-01T00:00:00Z', to: '2026-01-02T00:00:00Z' }, { group: '~__none__' })
  const params = new URLSearchParams(link.split('?')[1])
  assert.equal(params.get('distinct_names'), 'true')
  assert.equal(params.get('route_alias'), '~__none__')
  assert.equal(params.get('provider_name'), '~~~__none__')
  assert.equal(params.get('model'), '~__none__')
  const rows = [{ group: '__none__', group2: '~__none__' }, { group: '~__none__', group2: '~~__none__' }]
  const csv = usageCSV({ group: 'route', group2: 'provider' }, rows).split('\r\n')
  assert.ok(csv[1].startsWith('无 Route,__none__,'))
  assert.ok(csv[2].startsWith('__none__,~__none__,'))
})

test('CSV exports formula-like names as text without changing the underlying groups or numeric columns', () => {
  const names = ["'=sample", "''=sample", '=sample', '+sample', '-sample', '@sample', ' =label', '\tname', '＝name']
  for (const name of names) {
    const row = { group: name, group2: name, requests: 12, cost_nano: 42_000_000 }
    const csv = usageCSV({ group: 'model', group2: 'key' }, [row]).split('\r\n')[1]
    assert.ok(csv.startsWith(`'${name},'${name},12,`), JSON.stringify(name))
    assert.ok(csv.includes(',0.042,'))
    assert.equal(row.group, name)
  }
})

test('the CSV escapes names and keeps unknown amounts blank', () => {
  const row = { group: 'a,"b"\nc', group2: 'api', requests: 1, cost_nano: 4_200_000, savings_nano: null, success_rate: null }
  const [header, ...rest] = usageCSV({ group: 'model', group2: 'source' }, [row]).split('\r\n')
  assert.ok(header.startsWith('\ufeff模型,来源,请求,'))
  assert.ok(rest.join('\r\n').startsWith('"a,""b""\nc",公共 API,1,'))
  assert.match(rest[0], /,0\.0042,,,/)
})

test('cost composition is absent without priced requests', () => {
  assert.equal(costComposition(null), null)
  assert.equal(costComposition({ requests: 1, input_cost_nano: 0, cached_input_cost_nano: 0, cache_write_cost_nano: 0, output_cost_nano: 0, uncached_input_tokens: 5, cached_input_tokens: 0, cache_write_tokens: 0, output_tokens: 0 }), null)
})

test('cache savings use the current breakdown, including audio, even when historical prices differ', () => {
  const cost_breakdown = {
    requests: 2, input_cost_nano: 80, cached_input_cost_nano: 20, cache_write_cost_nano: 10,
    audio_input_cost_nano: 30, output_cost_nano: 50, audio_duration_cost_nano: 10,
  }
  const totals = { cost_breakdown, cost_nano: 900, savings_nano: 50 }
  assert.equal(cacheSavingsRate(totals), 0.2)
  assert.equal(cacheSavingsRate({ ...totals, cost_breakdown: null }), null)
  assert.equal(cacheSavingsRate({ ...totals, savings_nano: -50 }), null)
  assert.equal(cacheSavingsRate({ ...totals, savings_nano: 0 }), null)
  assert.equal(cacheSavingsRate({
    savings_nano: 50,
    cost_breakdown: { requests: 1, input_cost_nano: 0, cached_input_cost_nano: 0, cache_write_cost_nano: 0, output_cost_nano: 0 },
  }), 1)
})

const savingsChart = (...groups) => chartLayout({
  bucket: 'day', split: 'route', metric: 'savings', width: 320,
  series: series(...groups.map((amounts, index) => ({
    value: String(index), points: amounts.map(savings_nano => point({ savings_nano })),
  }))),
})

test('negative savings use a top zero axis and distinct labels down to one nano USD', () => {
  const chart = savingsChart([-1, null, -2, 0])
  assert.equal(chart.empty, false)
  assert.deepEqual(chart.totals, [-1, 0, -2, 0])
  assert.deepEqual(chart.ticks.map(tick => tick.value), [-2, -1, 0])
  assert.deepEqual(chart.ticks.map(tick => tick.label), ['-$0.000000002', '-$0.000000001', '$0'])
  assert.equal(chart.ticks.at(-1).y, chart.plot.top)
  assert.deepEqual(chart.bars.map(bar => bar.bucket), [0, 2])
  assert.ok(chart.bars.every(bar => bar.y === chart.plot.top))
  assert.equal(chart.bars[1].height, chart.plot.height)
  assert.equal(chart.bars[0].height * 2, chart.bars[1].height)
})

test('positive and negative savings stack separately at one scale even if their net is zero', () => {
  const chart = savingsChart([3], [-1], [1], [-3])
  assert.equal(chart.empty, false)
  assert.deepEqual(chart.totals, [0])
  const zero = chart.ticks.find(tick => tick.value === 0).y
  const [up, down, upper, lower] = chart.bars
  assert.equal(up.y + up.height, zero)
  assert.equal(down.y, zero)
  assert.equal(upper.y + upper.height, up.y)
  assert.equal(lower.y, down.y + down.height)
  assert.equal(up.height, 3 * down.height)
  assert.equal(upper.height, down.height)
  assert.equal(lower.height, up.height)
  assert.equal(upper.y, chart.plot.top)
  assert.equal(lower.y + lower.height, chart.plot.top + chart.plot.height)
})

test('signed savings span both extrema across buckets and keep signed net totals', () => {
  const chart = savingsChart([8, -6, 0], [-3, -5, null], [2, 1, 0])
  assert.deepEqual(chart.totals, [7, -10, 0])
  assert.ok(chart.ticks[0].value <= -11)
  assert.ok(chart.ticks.at(-1).value >= 10)
  assert.equal(chart.ticks.filter(tick => tick.value === 0).length, 1)
  assert.ok(chart.bars.every(bar => bar.y >= chart.plot.top && bar.y + bar.height <= chart.plot.top + chart.plot.height))
})

test('nonnegative savings retain the original bottom axis, bar heights and empty state', () => {
  const chart = savingsChart([1, 4], [3, 0])
  assert.equal(chart.signed, false)
  assert.deepEqual(chart.ticks.map(tick => tick.value), axisTicks(4))
  assert.equal(chart.ticks[0].y, chart.plot.top + chart.plot.height)
  assert.deepEqual(chart.bars.map(bar => bar.height), [54, 162, 216])
  assert.equal(savingsChart([null, 0]).empty, true)
})

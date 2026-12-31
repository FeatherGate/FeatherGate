// Behaviour of the shipped 使用统计 page, checked through the browser. Run: npm run test:e2e
import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import { after, before, test } from 'node:test'
import { launch, until, withConsole } from './harness.mjs'
import { breakdown, emptyUsageResponse, metrics, NOW, usageResponse } from './usage.fixture.mjs'

let browser
before(async () => { browser = await launch() })
after(() => browser?.close())

const FROM_30D = '2026-11-20T16:00:00.000Z' // 2026-11-21 00:00 in Asia/Shanghai
const DEFAULT_QUERY = { from: FROM_30D, to: NOW, timezone: 'Asia/Shanghai', end_exclusive: 'true', distinct_names: 'true', bucket: 'auto', group: 'route', metric: 'cost' }

async function usagePage({ hash = '#/usage', usage = request => ({ body: usageResponse(request.query) }), routes = {}, ...options }, body) {
  await withConsole(browser, { hash, now: NOW, routes: { 'GET /usage': usage, ...routes }, ...options }, async ({ page, requests }) => {
    const sent = () => requests.filter(request => request.path === '/usage')
    const idle = () => until(async () => assert.equal(await page.locator('.gw-usage-loading').count(), 0))
    // Perform an action that must send exactly one usage request, and return its query.
    const query = async action => {
      const count = sent().length
      await action()
      await until(() => assert.ok(sent().length > count, 'no usage request was sent'))
      await idle()
      assert.equal(sent().length, count + 1)
      return sent().at(-1).query
    }
    await until(() => assert.equal(sent().length, 1))
    await idle()
    await body({
      page, requests, sent, query,
      hash: () => page.evaluate(() => window.location.hash),
      select: label => page.getByLabel(label, { exact: true }),
      names: () => page.locator('.gw-usage-table tbody tr td:first-child strong').allTextContents(),
      cells: row => page.locator('.gw-usage-table tbody tr').nth(row).locator('td').allTextContents(),
      heads: () => page.locator('.gw-usage-table thead th').allTextContents(),
    })
  })
}

test('the default view requests 30 Shanghai days by route and shows totals with period changes', () => usagePage({}, async ({ page, sent, hash, cells, names }) => {
  assert.deepEqual(sent()[0].query, DEFAULT_QUERY)
  assert.equal(await hash(), '#/usage')
  assert.equal(await page.locator('.gw-usage-range-text').innerText(), '截至 18:30')
  assert.equal(await page.locator('.gw-usage .page-header p, .gw-usage-chart-panel header p').count(), 0)
  assert.equal(await page.locator('.gw-usage-toolbar .setting-help, .gw-usage-controls .setting-help, .gw-usage h2 .setting-help').count(), 0)
  assert.deepEqual(await page.locator('.gw-usage-kpis .setting-help').evaluateAll(items => items.map(item => item.getAttribute('aria-label'))), ['了解费用', '了解缓存节省', '了解耗时 p95'])
  await page.getByRole('button', { name: '了解费用', exact: true }).click()
  assert.match(await page.getByRole('tooltip').innerText(), /请求时的价格/)
  await page.keyboard.press('Escape')
  const toggle = page.getByRole('button', { name: '筛选条件', exact: true })
  assert.equal(await toggle.getAttribute('aria-expanded'), 'false')
  await toggle.click()
  assert.equal(await page.locator('#usage-filter-fields select:visible').count(), 12)
  assert.equal(await page.locator('#usage-filter-fields .setting-help, .gw-usage-select select[aria-describedby]').count(), 0)
  await page.keyboard.press('Tab')
  assert.equal(await page.locator(':focus').getAttribute('aria-label'), '了解筛选条件')
  assert.match(await page.getByRole('tooltip').innerText(), /应用筛选前的请求数/)
  await page.keyboard.press('Escape')
  await toggle.click()
  const help = page.getByRole('button', { name: '了解缓存节省', exact: true })
  const bounds = await help.evaluate(node => {
    const card = node.parentElement.querySelector('.gw-usage-kpi').getBoundingClientRect()
    const trigger = node.getBoundingClientRect()
    return trigger.top >= card.top && trigger.bottom <= card.bottom && trigger.right <= card.right
  })
  assert.equal(bounds, true)
  await help.click()
  assert.match(await page.getByRole('tooltip').innerText(), /当前|现价/)
  await page.keyboard.press('Escape')
  assert.equal(await hash(), '#/usage')
  assert.equal(sent().length, 1)
  const kpis = await page.locator('.gw-usage-kpi').evaluateAll(cards => cards.map(card => [...card.children].map(part => part.textContent)))
  assert.deepEqual(kpis, [
    ['费用', '$4.25↑ 25%', '按量计费 120 次 · 10 次未计价'],
    ['Tokens', '2.12M持平', '输入 2M · 输出 120K · 缓存命中 40.0% · 3 次估算'],
    ['缓存节省', '$0.54', '按现价估算 · 少付 11.3%'],
    ['请求', '197↓ 50%', '已结束请求成功率 94.4% · 失败 11 · 进行中 2'],
    ['耗时 p95', '12.4 s↑ 24%', 'p50 850 ms · TTFT p50 420 ms'],
  ])
  assert.deepEqual(await names(), ['route-alpha', 'route-free', 'route, "beta"', '无 Route'])
  assert.deepEqual(await cells(0), ['route-alphaprovider-one · $2.00 / $10.00 每 1M · 缓存 $0.2', '120成功率 95.0%', '1.5M / 90K缓存命中 40.0%', '$4.25', '$0.54', '900 ms / 12.4 sTTFT p50 420 ms', '↓ 15%', '查看'])
  assert.deepEqual(await cells(1), ['route-freeprovider-one · 免费', '60', '500K / 30K缓存命中 40.0%', '$0', '—', '100 ms / 200 ms', '新出现', '查看'])
  assert.deepEqual(await cells(2), ['route, "beta"已删除或无 Route', '10', '0 / 0', '—10 次未计价', '—', '1.00 s / 2.00 s', '—', '查看'])
  assert.deepEqual(await cells(3), ['无 Route', '7成功率 0.0%', '0 / 0', '—', '—', '— / —', '新出现', '查看'])
}))

for (const timezoneId of ['Asia/Shanghai', 'America/New_York']) {
  test(`range buttons default to gateway days in a ${timezoneId} browser`, () => usagePage({ timezoneId }, async ({ page, query, hash }) => {
    const pick = name => query(() => page.getByRole('group', { name: '时间范围' }).getByRole('button', { name, exact: true }).click())
    for (const [name, range, from] of [
      ['今天', 'today', '2026-12-19T16:00:00.000Z'], ['24 小时', '24h', '2026-12-19T10:30:00.000Z'], ['7 天', '7d', '2026-12-13T16:00:00.000Z'],
      ['90 天', '90d', '2026-09-21T16:00:00.000Z'], ['全部', 'all', '2019-12-31T16:00:00.000Z'],
    ]) {
      assert.deepEqual(await pick(name), { ...DEFAULT_QUERY, from, ...(range === 'all' ? { all_time: 'true' } : {}) })
      assert.equal(await hash(), `#/usage?range=${range}`)
    }
    assert.deepEqual(await pick('30 天'), DEFAULT_QUERY)
    assert.equal(await hash(), '#/usage')
  }))
}

test('a custom range starts from the current one, includes its last day and never ends in the future', () => usagePage({ hash: '#/usage?range=7d' }, async ({ page, query, hash, select }) => {
  const opened = await query(() => page.getByRole('button', { name: '自定义', exact: true }).click())
  assert.equal(await select('开始日期').inputValue(), '2026-12-14')
  assert.equal(await select('结束日期').inputValue(), '2026-12-20')
  await page.getByRole('button', { name: '了解结束日期', exact: true }).click()
  const tip = page.getByRole('tooltip')
  assert.match(await tip.innerText(), /包含结束日/)
  assert.equal(await select('结束日期').getAttribute('aria-describedby'), await tip.getAttribute('id'))
  await page.keyboard.press('Escape')
  assert.deepEqual([opened.from, opened.to], ['2026-12-13T16:00:00.000Z', NOW])
  assert.equal(await page.locator('.gw-usage-range-text').innerText(), '截至 18:30')
  const closed = await query(() => select('结束日期').fill('2026-12-15'))
  assert.deepEqual([closed.from, closed.to], ['2026-12-13T16:00:00.000Z', '2026-12-15T16:00:00.000Z'])
  assert.equal(await hash(), '#/usage?range=custom&from=2026-12-14&to=2026-12-15')
  assert.equal(await page.locator('.gw-usage-range-text').count(), 0)
}))

test('a 25-hour day keeps both hourly labels, the inclusive CSV date and exact log bounds', () => usagePage({
  hash: '#/usage?range=custom&from=2026-11-01&to=2026-11-01&bucket=hour',
  usage: ({ query }) => {
    const body = usageResponse(query)
    body.series.buckets = [4, 5, 6].map(hour => ({ start: `2026-11-01T0${hour}:00:00Z` }))
    return { body }
  },
}, async ({ page, query }) => {
  await page.evaluate(() => localStorage.setItem('gateway.console.timeZone', 'America/New_York'))
  const { timezone, from, to } = await query(() => page.reload())
  assert.deepEqual([timezone, from, to], ['America/New_York', '2026-11-01T04:00:00.000Z', '2026-11-02T05:00:00.000Z'])
  const chart = page.locator('.gw-usage-chart')
  const labels = ['00:00', '01:00 UTC-4', '01:00 UTC-5']
  assert.deepEqual((await chart.locator('text').allTextContents()).slice(-3), labels)
  for (const index of [1, 2]) {
    await chart.locator('svg rect[fill="transparent"]').nth(index).hover()
    assert.equal(await chart.locator('.gw-usage-tooltip strong').textContent(), '11-01 ' + labels[index])
  }
  const [download] = await Promise.all([page.waitForEvent('download'), page.getByRole('button', { name: '导出 CSV' }).click()])
  assert.equal(download.suggestedFilename(), 'gateway-usage-2026-11-01-2026-11-01-route.csv')
  const href = await page.locator('.gw-usage-table tbody a').first().getAttribute('href')
  assert.deepEqual(Object.fromEntries(new URLSearchParams(href.split('?')[1])), { from, to, end_exclusive: 'true', route_alias: 'route-alpha' })
}))

test('a small screen fits the English date controls and cutoff in a fixed-offset zone', () => usagePage({
  viewport: { width: 360, height: 780 }, hash: '#/usage?range=today',
}, async ({ page, query }) => {
  await page.evaluate(() => {
    localStorage.setItem('gateway.console.language', 'en')
    localStorage.setItem('gateway.console.timeZone', '+05:45')
  })
  const { timezone, from } = await query(() => page.reload())
  assert.deepEqual([timezone, from], ['+05:45', '2026-12-19T18:15:00.000Z'])
  await query(() => page.getByRole('button', { name: 'Custom', exact: true }).click())
  assert.equal(await page.locator('.gw-usage-range-text').innerText(), 'As of 16:15')
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true)
}))

test('a mismatched time zone invalidates the report, including exports and log links', () => usagePage({
  usage: ({ query }) => {
    const body = usageResponse(query)
    body.range.timezone = 'UTC'
    return { body }
  },
}, async ({ page }) => {
  assert.match(await page.getByRole('alert').innerText(), /时区不符/)
  assert.equal(await page.locator('.gw-usage-table, .gw-usage-chart, .gw-usage-range-text').count(), 0)
}))

test('changing zone refetches even a rolling window and hides the old report while waiting', async () => {
  let release
  const gate = new Promise(done => { release = done })
  await usagePage({
    hash: '#/usage?range=24h',
    usage: async ({ query }) => {
      if (query.timezone === 'UTC') await gate
      return { body: usageResponse(query) }
    },
  }, async ({ page, sent }) => {
    assert.equal(await page.locator('.gw-usage-range-text').innerText(), '截至 18:30')
    try {
      await page.locator('.topbar .display-trigger').click()
      const dialog = page.getByRole('dialog')
      await dialog.locator('[data-preference=zone]').selectOption('UTC')
      await dialog.locator('.modal-footer button').click()
      await until(() => assert.equal(sent().length, 2))
      assert.deepEqual(sent()[1].query, { ...sent()[0].query, timezone: 'UTC' })
      assert.equal(await page.locator('.gw-usage-loading').count(), 1)
      assert.equal(await page.locator('.gw-usage-table, .gw-usage-chart, .gw-usage-range-text').count(), 0)
    } finally { release() }
    assert.equal(await page.locator('.gw-usage-range-text').innerText(), '截至 10:30')
    assert.equal(await page.locator('.gw-usage-table').count(), 1)
  })
})

test('a bookmarked view is restored, and unknown values fall back to defaults', async () => {
  await usagePage({ hash: '#/usage?range=24h&bucket=hour&metric=tokens&split=source&group=key&group2=model&sort=requests&desc=0&f.provider=provider-one' }, async ({ page, sent, select, heads }) => {
    assert.deepEqual(sent()[0].query, { ...DEFAULT_QUERY, from: '2026-12-19T10:30:00.000Z', bucket: 'hour', group: 'key', metric: 'tokens', group2: 'model', split: 'source', provider: 'provider-one' })
    for (const [label, value] of [['粒度', 'hour'], ['指标', 'tokens'], ['拆分', 'source'], ['分组', 'key'], ['再按', 'model'], ['Provider', 'provider-one']]) {
      assert.equal(await select(label).inputValue(), value)
    }
    assert.deepEqual((await heads()).slice(0, 3), ['Key', '模型', '请求'])
    assert.equal(await page.locator('th[aria-sort="ascending"]').textContent(), '请求')
  })
  await usagePage({ hash: '#/usage?range=year&bucket=minute&metric=nope&split=nope&group=nope&group2=nope' }, async ({ sent, hash }) => {
    assert.deepEqual(sent()[0].query, DEFAULT_QUERY)
    assert.equal(await hash(), '#/usage')
  })
})

test('opening another usage link while the page is shown applies that view', () => usagePage({ hash: '#/usage?range=7d&f.key=alice' }, async ({ page, query, select }) => {
  const next = await query(() => page.evaluate(() => { window.location.hash = '#/usage?group=model' }))
  assert.deepEqual(next, { ...DEFAULT_QUERY, group: 'model' })
  assert.equal(await select('Key').inputValue(), '')
}))

test('filters combine, keep a selected value that is missing from the range, and clear together', () => usagePage({ hash: '#/usage?f.model=retired-model' }, async ({ page, query, hash, select }) => {
  assert.equal(await select('模型').locator('option:checked').textContent(), 'retired-model · 0')
  assert.deepEqual(await select('结果').locator('option').allTextContents(), ['全部', '成功 · 184', '失败 · 11', '进行中 · 2'])
  assert.deepEqual(await query(() => select('结果').selectOption('failure')), { ...DEFAULT_QUERY, model: 'retired-model', outcome: 'failure' })
  assert.equal(await hash(), '#/usage?f.model=retired-model&f.outcome=failure')
  assert.deepEqual(await query(() => select('模型').selectOption('')), { ...DEFAULT_QUERY, outcome: 'failure' })
  await query(() => select('Key').selectOption('alice'))
  assert.deepEqual(await query(() => page.getByRole('button', { name: '清除 2 个筛选' }).click()), DEFAULT_QUERY)
}))

test('drilling into a row filters by it and regroups by the next free dimension', async () => {
  await usagePage({}, async ({ page, query, hash }) => {
    const drill = name => query(() => page.locator('.gw-usage-drill', { hasText: name }).first().click())
    assert.deepEqual(await drill('route-alpha'), { ...DEFAULT_QUERY, group: 'key', route: 'route-alpha' })
    assert.deepEqual(await drill('alice'), { ...DEFAULT_QUERY, group: 'model', route: 'route-alpha', key: 'alice' })
    assert.equal(await hash(), '#/usage?group=model&f.route=route-alpha&f.key=alice')
  })
  await usagePage({ hash: '#/usage?group=key&group2=model&split=model' }, async ({ page, query }) => {
    assert.deepEqual(await query(() => page.locator('.gw-usage-drill').first().click()), { ...DEFAULT_QUERY, key: 'alice', model: 'chat-large' })
  })
})

test('sorting reorders rows locally, is kept in the link and resets when the metric changes', () => usagePage({}, async ({ page, sent, query, names, hash }) => {
  // Matched by text: the CSS sort arrow becomes part of the accessible name once sorted.
  const head = name => page.locator('.gw-usage-table thead button').filter({ hasText: new RegExp(`^${name}$`) })
  await head('请求').click()
  assert.deepEqual(await names(), ['route-alpha', 'route-free', 'route, "beta"', '无 Route'])
  assert.equal(await hash(), '#/usage?sort=requests')
  await head('请求').click()
  assert.deepEqual(await names(), ['无 Route', 'route, "beta"', 'route-free', 'route-alpha'])
  assert.equal(await hash(), '#/usage?sort=requests&desc=0')
  // Missing latencies sort below every measured one.
  await head('耗时 p50 / p95').click()
  assert.deepEqual(await names(), ['route-alpha', 'route, "beta"', 'route-free', '无 Route'])
  assert.equal(sent().length, 1)
  assert.deepEqual(await query(() => page.locator('.gw-usage-kpi', { hasText: '缓存节省' }).click()), { ...DEFAULT_QUERY, metric: 'savings' })
  assert.equal(await page.locator('.gw-usage-kpi[aria-pressed="true"] .gw-usage-kpi-label').textContent(), '缓存节省')
  assert.equal(await page.locator('th[aria-sort="descending"]').count(), 0)
  assert.equal(await hash(), '#/usage?metric=savings')
}))

test('grouping changes the columns: secondary dimension, and stream timing for transport dimensions', () => usagePage({}, async ({ query, select, heads, cells }) => {
  const common = ['请求', 'Tokens 入 / 出', '费用', '缓存节省', '耗时 p50 / p95']
  assert.deepEqual(await heads(), ['Route', ...common, '环比', '请求日志'])
  assert.equal((await query(() => select('再按').selectOption('model'))).group2, 'model')
  assert.deepEqual(await heads(), ['Route', '模型', ...common, '环比', '请求日志'])
  // Grouping by the secondary dimension drops it.
  assert.deepEqual(await query(() => select('分组').selectOption('model')), { ...DEFAULT_QUERY, group: 'model' })
  await query(() => select('分组').selectOption('endpoint'))
  assert.deepEqual(await heads(), ['端点', ...common, '首事件 p50 / p95', '首文字 p50 / p95', '环比', '请求日志'])
  assert.deepEqual((await cells(1)).slice(0, 1), ['旧记录 / 未记录'])
  assert.deepEqual((await cells(0)).slice(6, 8), ['210 ms / 640 ms190 样本', '—'])
}))

test('a model literally named __other__ remains selectable beside the aggregate', () => usagePage({
  hash: '#/usage?split=model',
  usage: ({ query }) => {
    const body = usageResponse(query)
    if (query.split === 'model') {
      const [model, , aggregate] = body.series.groups
      body.series.groups = [{ ...model, value: '__other__', other: false }, { ...aggregate, other: true }]
    }
    return { body }
  },
}, async ({ page, query }) => {
  const legend = page.locator('.gw-usage-legend')
  assert.deepEqual(await legend.locator('button.gw-usage-legend-item').allTextContents(), ['__other__$3.00'])
  assert.deepEqual(await legend.locator('span.gw-usage-legend-item').allTextContents(), ['其他$1.00'])
  assert.deepEqual(await query(() => legend.getByRole('button').click()), { ...DEFAULT_QUERY, model: '__other__' })
}))

test('the chart stacks additive metrics, draws rates as gapped lines and reports the hovered bucket', () => usagePage({ hash: '#/usage?split=source' }, async ({ page, query, select }) => {
  const chart = page.locator('.gw-usage-chart')
  const bars = chart.locator('svg rect:not([fill="transparent"])')
  assert.equal(await bars.count(), 4) // zero values draw nothing
  await chart.locator('svg rect[fill="transparent"]').nth(1).hover()
  assert.deepEqual(await chart.locator('.gw-usage-tooltip > *').allTextContents(), ['12-19', 'Playground$3.00', '公共 API$2.00', '其他$1.00', '合计$6.00'])
  assert.deepEqual(await chart.locator('.gw-usage-legend-item').allTextContents(), ['公共 API$3.00', 'Playground$3.00', '其他$1.00'])
  assert.equal(await chart.locator('button.gw-usage-legend-item').count(), 2) // "其他" is not a value to filter by
  await query(() => select('指标').selectOption('success_rate'))
  assert.equal(await bars.count(), 0)
  assert.equal(await chart.locator('svg path').count(), 3)
  assert.equal(await chart.locator('span.gw-usage-legend-item').innerText(), '其他（请求量前 2 名以外）')
  assert.equal(await chart.locator('svg circle').count(), 4) // null points are gaps
  assert.deepEqual(await query(() => chart.getByRole('button', { name: 'Playground' }).click()), { ...DEFAULT_QUERY, metric: 'success_rate', source: 'playground' })
  assert.equal(await select('拆分').inputValue(), '')
}))

test('a missing value between two measured ones breaks the line instead of joining them', () => usagePage({
  hash: '#/usage?metric=success_rate',
  usage: ({ query }) => {
    const response = usageResponse(query)
    response.series.groups = [{ value: '__all__', points: [0.9, null, 0.7].map(success_rate => metrics({ requests: 1, success_rate })) }]
    return { body: response }
  },
}, async ({ page }) => {
  const chart = page.locator('.gw-usage-chart svg')
  const commands = (await chart.locator('path').getAttribute('d')).replace(/[^A-Z]/g, '')
  assert.equal(commands, 'MM')
  assert.equal(await chart.locator('circle').count(), 2)
}))

test('cost composition lists priced parts, with audio time billed per minute', () => usagePage({
  usage: ({ query }) => ({ body: usageResponse(query, { totals: metrics({
    requests: 3, cost_nano: 1_000_000_000,
    cost_breakdown: breakdown({ requests: 3, uncached_input_tokens: 500_000, input_cost_nano: 750_000_000, audio_duration_ms: 150_000, audio_duration_cost_nano: 250_000_000 }),
  }) }) }),
}, async ({ page }) => {
  assert.equal(await page.locator('.gw-usage-composition-head span').textContent(), '3 次请求 · 估算 $1.00')
  assert.deepEqual(await page.locator('.gw-usage-composition-list > div').allTextContents(), [
    '未缓存输入$0.7575.0% · 500K tokens · 均价 $1.50/1M', '音频时长$0.2525.0% · 2.5 分钟 · 均价 $0.1/分钟',
  ])
}))

test('old missing-name bookmarks keep the combined query until the last ambiguous filter is cleared', () => usagePage({
  hash: '#/usage?f.route=__none__&f.provider=~__none__',
  usage: ({ query }) => {
    const body = usageResponse(query)
    const [first] = body.rows
    body.rows = [{ ...first, group: '__none__' }]
    return { body }
  },
}, async ({ page, sent, hash, query, select, names }) => {
  assert.deepEqual(await names(), ['无 Route / __none__'])
  assert.equal(sent()[0].query.distinct_names, undefined)
  assert.equal(sent()[0].query.route, '__none__')
  assert.equal(sent()[0].query.provider, '~__none__')
  assert.doesNotMatch(await hash(), /distinct_names/)
  const href = await page.locator('.gw-usage-table tbody a').getAttribute('href')
  const params = new URLSearchParams(href.split('?')[1])
  assert.equal(params.get('route_alias'), '__none__')
  assert.equal(params.get('provider_name'), '~__none__')
  assert.equal(params.has('distinct_names'), false)
  const refreshed = await query(() => select('Route').selectOption(''))
  assert.deepEqual(refreshed, { ...DEFAULT_QUERY, provider: '~~__none__' })
  assert.match(await select('Provider').locator('option:checked').innerText(), /^~__none__ ·/)
  assert.match(await hash(), /distinct_names=true/)
  assert.deepEqual(await names(), ['无 Route'])
}))

test('a recorded __none__ route is separate from missing data in the table, CSV and log link', () => usagePage({
  usage: ({ query }) => {
    const body = usageResponse(query)
    const [first, , , missing] = body.rows
    body.rows = [{ ...first, group: '~__none__' }, missing]
    body.routes = { '~__none__': body.routes['route-alpha'] }
    return { body }
  },
  routes: Object.fromEntries(['requests', 'keys', 'model-groups', 'routes', 'providers'].map(name => [`GET /${name}`, () => ({ body: { items: [], total: 0 } })])),
}, async ({ page, names, cells, requests, hash }) => {
  assert.deepEqual(await names(), ['__none__', '无 Route'])
  assert.match((await cells(0))[0], /provider-one/)
  const [download] = await Promise.all([page.waitForEvent('download'), page.getByRole('button', { name: '导出 CSV' }).click()])
  const csv = await readFile(await download.path(), 'utf8')
  assert.match(csv, /\r\n__none__,120,/)
  assert.match(csv, /\r\n无 Route,7,/)
  await page.locator('.gw-usage-table tbody a').first().click()
  const sent = () => requests.filter(r => r.path === '/requests')
  await until(() => assert.equal(sent().length, 1))
  assert.equal(sent()[0].query.route_alias, '~__none__')
  assert.equal(sent()[0].query.distinct_names, 'true')
  const tag = page.locator('button[data-filter=route_alias]')
  assert.match(await tag.innerText(), /· __none__/)
  await tag.click()
  await until(() => assert.equal(sent().length, 2))
  assert.equal(sent()[1].query.distinct_names, undefined)
  assert.equal(sent()[1].query.route_alias, undefined)
  assert.doesNotMatch(await hash(), /distinct_names|route_alias/)
}))

test('CSV export keeps exact costs, blanks unknown values and quotes names', () => usagePage({}, async ({ page }) => {
  const [download] = await Promise.all([page.waitForEvent('download'), page.getByRole('button', { name: '导出 CSV' }).click()])
  assert.equal(download.suggestedFilename(), 'gateway-usage-2026-11-21-2026-12-20-route.csv')
  assert.equal(await readFile(await download.path(), 'utf8'), '\ufeff' + [
    'Route,请求,成功,失败,进行中,成功率,输入 tokens,缓存命中 tokens,缓存写入 tokens,输出 tokens,思考 tokens,费用 USD,未计价成功请求,缓存节省 USD（按当前价格估算）,耗时 p50 ms,耗时 p95 ms,耗时 p99 ms,TTFT p50 ms,TTFT p95 ms,TTFT p99 ms,首事件 p50 ms,首事件 p95 ms,首文字 p50 ms,首文字 p95 ms',
    'route-alpha,120,114,6,0,0.9500,1500000,600000,50000,90000,30000,4.250000001,0,0.54,900,12400,30000,420,1800,2500,,,,',
    'route-free,60,60,0,0,1.0000,500000,200000,0,30000,0,0,0,,100,200,300,,,,,,,',
    '"route, ""beta""",10,10,0,0,1.0000,0,0,0,0,0,,10,,1000,2000,3000,,,,,,,',
    '无 Route,7,0,5,2,0.0000,0,0,0,0,0,,0,,,,,,,,,,,',
  ].join('\r\n') + '\r\n')
}))

for (const timezoneId of ['Asia/Shanghai', 'America/New_York']) {
  test('a row preserves both groups, snapshot names, exact result and precise response times in ' + timezoneId, () => usagePage({
    timezoneId,
    hash: '#/usage?group2=provider&f.key=alice&f.model=chat-large&f.outcome=failure&f.cost_type=paid&f.effort=high&f.failure_kind=timeout_idle&f.delivery=native_stream&f.stream_outcome=upstream_interrupted',
    usage: ({ query }) => ({ body: usageResponse(query, { range: { from: '2026-12-03T10:02:03.123Z', to: '2026-12-04T10:02:03.123Z', bucket: 'hour' } }) }),
    routes: Object.fromEntries(['requests', 'keys', 'model-groups', 'routes', 'providers'].map(name => [`GET /${name}`, () => ({ body: { items: [], total: 0 } })])),
  }, async ({ page, requests, hash }) => {
    await page.locator('.gw-usage-table tbody a').first().click()
    await until(() => assert.ok(requests.some(request => request.path === '/requests')))
    const expected = {
      from: '2026-12-03T10:02:03.123Z', to: '2026-12-04T10:02:03.123Z', end_exclusive: 'true',
      key_name: 'alice', model: 'chat-large', outcome: 'failure', route_alias: 'route-alpha', provider_name: 'provider-one',
      cost_type: 'paid', effort: 'high', failure_kind: 'timeout_idle', delivery: 'native_stream', stream_outcome: 'upstream_interrupted',
    }
    assert.deepEqual(Object.fromEntries(new URLSearchParams((await hash()).split('?')[1])), expected)
    assert.deepEqual(requests.find(request => request.path === '/requests').query, { limit: '30', offset: '0', ...expected })
    for (const field of ['cost_type','delivery','stream_outcome','failure_kind','effort','key_name','route_alias','provider_name']) {
      assert.equal(await page.locator(`[data-filter="${field}"]`).count(), 1)
    }
  }))
}

for (const [dimension, label, value] of [['delivery', '响应方式', 'native_stream'], ['stream_outcome', '流结束状态', 'complete']]) {
  test('a drill-down by ' + dimension + ' stays visible and can be cleared on its own', () =>
    usagePage({ hash: '#/usage?group=' + dimension + '&f.effort=high' }, async ({ page, query, select }) => {
      assert.deepEqual(await query(() => page.locator('.gw-usage-drill').first().click()), { ...DEFAULT_QUERY, group: 'key', effort: 'high', [dimension]: value })
      assert.equal(await select(label).inputValue(), value)
      assert.equal(await page.getByRole('button', { name: '清除 2 个筛选' }).count(), 1)
      assert.deepEqual(await query(() => select(label).selectOption('')), { ...DEFAULT_QUERY, group: 'key', effort: 'high' })
    }))
}

test('a failed filter change never offers links or exports for mismatched results', () =>
  usagePage({ usage: ({ query }) => query.effort ? { status: 503 } : { body: usageResponse(query) } }, async ({ page, query, select }) => {
    await page.getByRole('button', { name: '筛选条件', exact: true }).click()
    await query(() => select('推理强度').selectOption('high'))
    assert.equal(await page.getByRole('alert').count(), 1)
    assert.equal(await page.locator('.gw-usage-table tbody a').count(), 0)
    assert.equal(await page.getByRole('button', { name: /导出 CSV/ }).count(), 0)
    await query(() => select('推理强度').selectOption(''))
    assert.ok(await page.locator('.gw-usage-table tbody a').count())
  }))

test('an empty range shows explicit empty states and disables the export', () => usagePage({ usage: ({ query }) => ({ body: emptyUsageResponse(query) }) }, async ({ page }) => {
  assert.equal(await page.locator('.gw-usage-chart-empty').textContent(), '这个范围内没有可绘制的数据。')
  assert.equal(await page.locator('.gw-usage-table .empty-cell').textContent(), '这个范围内没有请求。')
  assert.equal(await page.locator('.gw-usage-composition').count(), 0)
  assert.equal(await page.getByRole('button', { name: '导出 CSV' }).isDisabled(), true)
  assert.equal(await page.locator('.gw-usage-kpi').first().textContent(), '费用—范围内没有按量计费请求')
}))

test('a truncated table names and exports the returned 500 rows only', () => usagePage({
  usage: ({ query }) => ({ body: usageResponse(query, {
    rows_truncated: true,
    rows: Array.from({ length: 500 }, (_, i) => ({ ...metrics({ requests: 1 }), group: 'fixture-' + (i + 1) })),
  }) }),
}, async ({ page }) => {
  assert.equal(await page.locator('.gw-usage-table header p').textContent(), '500 行（仅显示前 500 行）')
  const [download] = await Promise.all([page.waitForEvent('download'), page.getByRole('button', { name: '导出 CSV（仅前 500 行）' }).click()])
  const lines = (await readFile(await download.path(), 'utf8')).trimEnd().split('\r\n')
  assert.equal(lines.length, 501)
  assert.match(lines[500], /^fixture-500,/)
}))

test('usage explains the separate interruption count only for interrupted requests', () =>
  usagePage({ usage: ({ query }) => {
    const body = usageResponse(query)
    body.totals = { ...body.totals, requests: 198, interrupted: 1, success_rate: 184 / 196 }
    return { body }
  } }, async ({ page }) => {
    const help = page.getByRole('button', { name: '了解请求', exact: true })
    await help.click()
    assert.match(await page.getByRole('tooltip').innerText(), /中断.*不重复计入失败/)
  }))

test('a failed refresh reports the error, keeps the last data and recovers', async () => {
  let fail = false
  await usagePage({ usage: ({ query }) => fail ? { status: 400, body: { error: { message: 'synthetic failure', code: 'invalid_usage_query' } } } : { body: usageResponse(query) } }, async ({ page, query, names }) => {
    const refresh = () => query(() => page.getByRole('button', { name: '刷新', exact: true }).click())
    fail = true
    await refresh()
    assert.equal(await page.getByRole('alert').textContent(), '统计查询参数无效，请检查时间范围、粒度和分组。 synthetic failure')
    assert.equal((await names()).length, 4)
    fail = false
    await refresh()
    assert.equal(await page.getByRole('alert').count(), 0)
  })
})

test('a slow earlier response never replaces a newer view', async () => {
  let release
  const gate = new Promise(done => { release = done })
  const marked = (query, requests) => ({ body: usageResponse(query, { totals: metrics({ requests }) }) })
  await usagePage({
    usage: async ({ query }) => {
      if (query.from === '2026-12-13T16:00:00.000Z') { await gate; return marked(query, 7) }
      return marked(query, query.from === '2026-12-19T16:00:00.000Z' ? 1 : 30)
    },
  }, async ({ page, sent }) => {
    const requestsShown = () => page.locator('.gw-usage-kpi', { hasText: '成功率' }).locator('strong').textContent()
    await page.getByRole('button', { name: '7 天', exact: true }).click()
    await until(() => assert.equal(sent().length, 2))
    const cancelled = page.waitForEvent('requestfailed', request => request.url().includes('from=2026-12-13'))
    try {
      await page.getByRole('button', { name: '今天', exact: true }).click()
      assert.match((await cancelled).failure().errorText, /ABORTED/)
      await until(async () => assert.equal(await requestsShown(), '1'))
    } finally { release() }
    assert.equal(sent().length, 3)
    assert.equal(await page.getByRole('alert').count(), 0)
    assert.equal(await page.locator('.gw-usage-loading').count(), 0)
    await page.evaluate(() => new Promise(done => requestAnimationFrame(() => requestAnimationFrame(done))))
    assert.equal(await requestsShown(), '1')
  })
})

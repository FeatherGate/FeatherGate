// Behaviour of the shipped 请求日志 page, checked through the browser.
import assert from 'node:assert/strict'
import { after, before, test } from 'node:test'
import { attempt, attemptReasoning, group, key, list, NOW, provider, requestRow, route, runningRow } from './admin.fixture.mjs'
import { labelled, launch, sentBy, until, withConsole } from './harness.mjs'

let browser
before(async () => { browser = await launch() })
after(() => browser?.close())

const FIRST_PAGE = { limit: '30', offset: '0' }

async function requestsPage({ hash = '#/requests', rows = [requestRow()], total = rows.length, requests: reply, routes = {}, ...options }, body) {
  await withConsole(browser, {
    hash, now: NOW, ...options, routes: {
      'GET /requests': reply ?? (() => ({ body: { items: rows, total } })),
      'GET /keys': list(key()), 'GET /model-groups': list(group()), 'GET /routes': list(route()), 'GET /providers': list(provider()), ...routes,
    },
  }, async ({ page, requests, settled }) => {
    const table = page.locator('.gw-pages-requests')
    await until(async () => assert.notEqual(await table.locator('tbody').textContent(), '正在读取请求日志…'))
    await body({
      page, requests, settled, query: async action => (await sentBy(requests, 'GET /requests', action)).query,
      rows: () => table.locator('tbody tr').evaluateAll(items => items.map(row => [...row.cells].map(cell => cell.textContent))),
      open: async (index = 0) => {
        await table.getByRole('button', { name: '查看' }).nth(index).click()
        return page.getByRole('dialog', { name: '请求详情' })
      },
    })
  })
}

// The gateway reports the diagnostics of the final attempt as those of the request.
const completed = {
  version: 1, request_outcome: 'success', stream: {
    delivery_mode: 'native_stream', timing_version: 1, headers_ms: 180, first_event_ms: 210, output_first_ms: 420, output_last_ms: 1400, output_events: 12,
    progress_first_ms: 420, progress_last_ms: 1400, progress_events: 12, idle_timeout_ms: 300_000, finish_reasons: { 0: 'stop' }, expected_choices: 1,
    all_choices_finished: true, usage_received: true, terminal_received: true, completion_forwarded: true,
  },
}
const reasoned = requestRow({
  id: 'req-reasoned', fallback_count: 1, ttft_ms: 420, input_tokens: 1200, output_tokens: 300, cached_input_tokens: 800, reasoning_tokens: 120, cost_nano: 4_200_000,
  service_tier: 'default', usage_raw: { prompt_tokens: 1200 }, first_event_ms: 210, first_visible_text_ms: 480,
  reasoning: { version: 1, received_effort: 'low', policy_mode: 'force', policy_scope: 'model', policy_effort: 'max', effective_effort: 'max', received_parameters: { reasoning_effort: 'low' } },
  diagnostics: completed,
  attempts: [
    attempt({
      route_alias: 'route-beta', status: 'failed', http_status: 429, safe_error: 'rate limited',
      diagnostics: { version: 1, error_code: 'upstream_rate_limited', error_stage: 'headers', error_source: 'upstream', provider_error_message: 'quota exceeded' },
      reasoning: attemptReasoning({ input_effort: 'max', route_effort: 'max', mapped_effort: 'max', parameters: { reasoning_effort: 'max' } }),
    }),
    attempt({ ordinal: 2, ttft_ms: 420, diagnostics: completed, reasoning: attemptReasoning({ input_effort: 'max', route_effort: 'high', route_effort_rule: 'nearest' }) }),
  ],
  prompt: '[{"role":"user","content":"synthetic prompt"}]', response: 'synthetic answer',
})

const TOKENS = 5

test('rows summarise results, tokens, reasoning changes and unfinished requests', () => requestsPage({
  rows: [
    reasoned,
    requestRow({ id: 'req-failed', source: 'playground', key_name: 'Playground', route: '', provider: '', success: false, http_status: 502, final_error: 'all_routes_failed', usage_quality: 'unknown', attempts: [attempt({ status: 'failed', http_status: 500 })] }),
    requestRow({ id: 'req-interrupted', state: 'interrupted', success: false, http_status: 0, attempts: [], route: '', provider: '' }),
    requestRow({ id: 'req-audio', delivery_mode: 'nonstream', endpoint: '/v1/audio/transcriptions', audio_duration_seconds: 12.34 }),
    requestRow({ id: 'req-estimated', input_tokens: 10, usage_quality: 'estimated', delivery_mode: 'nonstream_synthesized', ttft_ms: 900 }),
  ],
  total: 65,
}, async ({ page, rows }) => {
  // How the cache is shown is covered below.
  assert.deepEqual((await rows()).map(cells => cells.with(TOKENS, cells[TOKENS].replace(/缓存命中 (—|[\d.]+%)| · 缓存 800/, ''))), [
    ['12/20 18:00', 'alicegeneral-chat', 'route-alphaprovider-one', '成功HTTP 200重试 1 次', '1.50 sTTFT 420 ms', '1,200 / 300思考 120', '$0.0042', 'low → highKey 强制 maxRoute 不支持 max，取最近档位', '查看'],
    ['12/20 18:00', 'Playgroundgeneral-chat', '最后尝试 route-alphaprovider-one', '失败模拟 HTTP 502', '1.50 sTTFT —', '—', '未知', '历史未记录', '查看'],
    ['12/20 18:00', 'alicegeneral-chat', '——', '已中断', '—未记录耗时', '—', '—', '历史未记录', '查看'],
    ['12/20 18:00', 'alicegeneral-chat', 'route-alphaprovider-one', '成功HTTP 200', '1.50 sTTFT —', '音频 12.3 秒按时长计费', '未知', '历史未记录', '查看'],
    ['12/20 18:00', 'alicegeneral-chat', 'route-alphaprovider-one', '成功HTTP 200', '1.50 s完整等待 900 ms', '10 / ?估算', '未知', '历史未记录', '查看'],
  ])
  assert.equal(await page.locator('.pagination > span').textContent(), '共 65 条 · 第 1 / 3 页')
}))

test('rows show the share of input tokens read from the cache, and a dash when it is unknown', () => requestsPage({
  rows: [
    reasoned,
    requestRow({ id: 'none', input_tokens: 1000, output_tokens: 10, cached_input_tokens: 0 }),
    requestRow({ id: 'unreported', input_tokens: 10, usage_quality: 'estimated' }),
    requestRow({ id: 'no-input', input_tokens: 0, output_tokens: 1, cached_input_tokens: 0 }),
    requestRow({ id: 'audio', audio_duration_seconds: 12.34 }),
    requestRow({ id: 'nothing' }),
    requestRow({ id: 'estimated', input_tokens: 10, output_tokens: 2, cached_input_tokens: 8, usage_quality: 'estimated' }),
    requestRow({ id: 'cache-unreported', input_tokens: 10, output_tokens: 2 }),
    requestRow({ id: 'impossible', input_tokens: 10, output_tokens: 2, cached_input_tokens: 11 }),
  ],
}, async ({ page, rows }) => {
  assert.deepEqual((await rows()).map(cells => cells[TOKENS]), [
    '1,200 / 300缓存命中 66.7%思考 120', '1,000 / 10缓存命中 0.0%', '10 / ?缓存命中 —估算', '0 / 1缓存命中 —', '音频 12.3 秒缓存命中 —按时长计费', '—缓存命中 —',
    '10 / 2缓存命中 —估算', '10 / 2缓存命中 —', '10 / 2缓存命中 —',
  ])
  assert.deepEqual(await page.locator('.gw-pages-requests th:has(.setting-help)').evaluateAll(headers => headers.map(th => th.dataset.column)), ['timing', 'tokens'])
  const cacheHelp = page.getByRole('button', { name: '了解Tokens 入 / 出' })
  await cacheHelp.hover()
  assert.match(await page.getByRole('tooltip').innerText(), /缓存命中率 = 缓存命中 tokens ÷ 输入 tokens/)
  await page.keyboard.press('Escape')
}))

test('one malformed options list cannot hide the other choices or clear a draft', async () => {
  let missing = true
  await requestsPage({
    hash: '#/requests?provider_id=31',
    routes: { 'GET /providers': () => missing ? { body: 'offline' } : list(provider())() },
  }, async ({ page, requests, settled }) => {
    const panel = page.locator('.gw-pages-filters')
    assert.deepEqual(await panel.locator('.setting-help').evaluateAll(items => items.map(item => item.getAttribute('aria-label'))), ['了解端点', '了解结果'])
    const providerField = labelled(panel, 'Provider')
    const model = labelled(panel, '模型')
    await panel.getByRole('button', { name: '重新读取选项' }).waitFor()
    assert.equal(await providerField.locator('option:checked').textContent(), 'ID 31')
    assert.equal(await labelled(panel, '下游 Key').locator('option').count(), 2)
    await model.fill('my draft')
    missing = false
    await panel.getByRole('button', { name: '重新读取选项' }).click()
    await settled()
    assert.equal(await providerField.locator('option:checked').textContent(), 'provider-one')
    assert.equal(await model.inputValue(), 'my draft')
    assert.equal(requests.filter(req => req.path === '/requests').length, 1)
  })
})

test('every filter reaches the API, survives paging and clears together', () => requestsPage({ total: 65 }, async ({ page, query, requests }) => {
  assert.deepEqual(requests.find(request => request.path === '/requests').query, FIRST_PAGE)
  const toggle = page.locator('.gw-pages-filter-toggle')
  assert.equal(await toggle.getAttribute('aria-expanded'), 'false')
  await toggle.click()
  const field = name => labelled(page.locator('.gw-pages-filters'), name)
  await field('开始时间').fill('2026-12-19T08:00')
  await field('结束时间').fill('2026-12-20T09:30')
  await field('来源').selectOption('api')
  await field('下游 Key').selectOption({ label: 'alice' })
  await field('Model Group').selectOption({ label: 'general-chat' })
  await field('实际 Route').selectOption({ label: 'route-alpha' })
  await field('Provider').selectOption({ label: 'provider-one' })
  await field('结果').selectOption({ label: '未完整结束（含下游断开）' })
  await field('重试').selectOption({ label: '发生' })
  await field('HTTP 状态').fill('429')
  await field('模型').fill('general-chat')
  const filters = {
    from: '2026-12-19T00:00:00.000Z', to: '2026-12-20T01:30:00.000Z', source: 'api', key_id: '11', group_id: '51', route_id: '21', provider_id: '31',
    success: 'false', fallback: 'true', http_status: '429', model: 'general-chat', endpoint: '/v1/responses',
  }
  // Choosing an endpoint applies all filters at once; the others wait for the button.
  assert.deepEqual(await query(() => field('端点').selectOption({ label: 'Responses · 创建' })), { ...FIRST_PAGE, ...filters })
  assert.equal(await toggle.textContent(), '筛选 · 已启用 12 项')
  await query(() => page.getByRole('button', { name: '应用筛选' }).click()).then(sent => assert.deepEqual(sent, { ...FIRST_PAGE, ...filters }))
  assert.deepEqual(await query(() => page.getByRole('button', { name: '下一页' }).click()), { limit: '30', offset: '30', ...filters })
  // Clearing starts again from the first page.
  assert.deepEqual(await query(() => page.getByRole('button', { name: '清空' }).click()), FIRST_PAGE)
  assert.equal(new URL(page.url()).hash, '#/requests')
  await until(async () => assert.equal(await page.locator('.pagination > span').textContent(), '共 65 条 · 第 1 / 3 页'))
}))

test('a usage link keeps Shanghai boundaries and historical filters across apply, paging and individual removals', async () => {
  const filters = {
    from: '2026-12-19T16:00:02Z', to: '2026-12-20T10:30:59.123Z', end_exclusive: 'true',
    key_name: 'retired + Key', provider_name: '__none__', route_alias: '__none__', model: 'general-chat',
    source: 'playground', endpoint: '/v1/audio/transcriptions', outcome: 'failure', cost_type: 'none', effort: 'unspecified',
    delivery: 'legacy_stream', stream_outcome: 'client_canceled', failure_kind: 'client_cancelled',
  }
  await requestsPage({ hash: `#/requests?${new URLSearchParams(filters)}`, timezoneId: 'America/Los_Angeles', total: 65 }, async ({ page, query, requests }) => {
    const panel = page.locator('.gw-pages-filters')
    const field = name => labelled(panel, name)
    const tag = name => panel.locator(`button[data-filter="${name}"]`)
    assert.deepEqual(requests.find(request => request.path === '/requests').query, { ...FIRST_PAGE, ...filters })
    assert.equal(await page.locator('[data-current-zone]').innerText(), '上海')
    assert.doesNotMatch(await page.locator('main').innerText(), /Asia\/Shanghai|GMT\+8/)
    assert.equal(await field('开始时间').inputValue(), '2026-12-20T00:00:02')
    assert.equal(await field('结束时间').inputValue(), '2026-12-20T18:30:59.123')
    assert.equal(await field('不含结束时间').isChecked(), true)
    assert.equal(await field('端点').inputValue(), filters.endpoint)
    assert.equal(await field('结果').inputValue(), 'failure')
    assert.equal(await field('下游 Key').inputValue(), '')
    for (const [name, text] of Object.entries({
      key_name: 'retired + Key', provider_name: '无 Provider', route_alias: '无 Route', cost_type: '无 Route',
      effort: '未指定', delivery: '历史流式', stream_outcome: '客户端取消', failure_kind: '客户端取消',
    })) assert.ok((await tag(name).textContent()).includes(text), name)
    assert.deepEqual(await query(() => page.getByRole('button', { name: '应用筛选' }).click()), { ...FIRST_PAGE, ...filters })
    await field('模型').fill('draft')
    assert.deepEqual(await query(() => page.getByRole('button', { name: '下一页' }).click()), { ...FIRST_PAGE, offset: '30', ...filters })
    await panel.locator('.gw-pages-filter-toggle').click()
    assert.equal(await field('结果').isVisible(), false)
    for (const name of ['provider_name', 'effort', 'to']) {
      delete filters[name]
      if (name === 'to') delete filters.end_exclusive
      assert.deepEqual(await query(() => tag(name).click()), { ...FIRST_PAGE, ...filters })
      assert.equal(await tag(name).count(), 0)
      assert.deepEqual(Object.fromEntries(new URLSearchParams(new URL(page.url()).hash.split('?')[1])), filters)
    }
    await panel.locator('.gw-pages-filter-toggle').click()
    assert.equal(await field('模型').inputValue(), 'draft')
    await field('开始时间').fill('2026-12-20T08:00')
    assert.deepEqual(await query(() => page.getByRole('button', { name: '应用筛选' }).click()), {
      ...FIRST_PAGE, ...filters, model: 'draft', from: '2026-12-20T00:00:00.000Z',
    })
  })
})

test('same-page links reset paging and drafts, and exact outcomes stay distinct from legacy non-success', () => requestsPage({
  hash: '#/requests?status=failed&key_id=999&group_id=998&route_id=997&provider_id=996', total: 65,
}, async ({ page, query, requests }) => {
  const field = name => labelled(page.locator('.gw-pages-filters'), name)
  const legacy = { success: 'false', key_id: '999', group_id: '998', route_id: '997', provider_id: '996' }
  assert.deepEqual(requests.find(request => request.path === '/requests').query, { ...FIRST_PAGE, ...legacy })
  for (const [name, id] of [['下游 Key', '999'], ['Model Group', '998'], ['实际 Route', '997'], ['Provider', '996']]) {
    assert.equal(await field(name).inputValue(), id)
    assert.equal(await field(name).locator('option:checked').textContent(), `ID ${id}`)
  }
  await field('模型').fill('unsaved')
  assert.deepEqual(await query(() => page.getByRole('button', { name: '下一页' }).click()), { ...FIRST_PAGE, offset: '30', ...legacy })
  const follow = hash => query(() => page.evaluate(value => { location.hash = value }, hash))
  assert.deepEqual(await follow('#/requests?outcome=running'), { ...FIRST_PAGE, outcome: 'running' })
  assert.equal(await field('模型').inputValue(), '')
  assert.equal(await field('结果').inputValue(), 'running')
  for (const outcome of ['interrupted', 'failure', 'success', 'running']) {
    await field('结果').selectOption(outcome)
    assert.deepEqual(await query(() => page.getByRole('button', { name: '应用筛选' }).click()), { ...FIRST_PAGE, outcome })
    assert.equal(new URL(page.url()).hash, `#/requests?outcome=${outcome}`)
  }
  assert.deepEqual(await follow('#/requests?success=false'), { ...FIRST_PAGE, success: 'false' })
  assert.equal(await field('结果').inputValue(), 'failed')
  assert.deepEqual(await follow('#/requests'), FIRST_PAGE)
  assert.equal(await page.locator('.gw-pages-filter-toggle').textContent(), '筛选 · 已启用 0 项')
}))

test('an expanded filter panel with long snapshot names fits a phone', () => requestsPage({
  hash: `#/requests?key_name=${'historical-name-'.repeat(10)}&to=2026-12-20T10:30:59.999Z&end_exclusive=true`,
  viewport: { width: 390, height: 844 },
}, async ({ page }) => {
  assert.equal(await page.locator('.gw-pages-filter-toggle').getAttribute('aria-expanded'), 'true')
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), 390)
}))

test('a slow page change hides previous results and leaves the failed page available for retry', async () => {
  let release
  const gate = new Promise(done => { release = done })
  let secondPage = 0
  await requestsPage({ requests: async ({ query }) => {
    if (query.offset === '0') return { body: { items: [requestRow()], total: 65 } }
    if (++secondPage === 1) {
      await gate
      return { status: 503, body: { error: 'page unavailable' } }
    }
    return { body: { items: [requestRow({ key_name: 'second' })], total: 65 } }
  } }, async ({ page, query, rows, settled }) => {
    const footer = page.locator('.pagination > span')
    const next = { ...FIRST_PAGE, offset: '30' }
    assert.deepEqual(await query(() => page.getByRole('button', { name: '下一页' }).click()), next)
    try {
      assert.deepEqual(await rows(), [['正在读取请求日志…']])
      assert.equal(await footer.textContent(), '第 2 页')
    } finally { release() }
    await settled()
    assert.equal(await page.getByRole('alert').textContent(), 'page unavailable')
    assert.deepEqual(await rows(), [])
    assert.equal(await footer.textContent(), '第 2 页')
    assert.equal(await page.getByRole('button', { name: '上一页' }).isEnabled(), true)
    assert.deepEqual(await query(() => page.getByRole('button', { name: '刷新' }).click()), next)
    await settled()
    assert.match((await rows())[0][1], /^second/)
    assert.equal(await footer.textContent(), '共 65 条 · 第 2 / 3 页')
  })
})

test('a new hash hides old details and totals even if the new filters fail', async () => {
  let release
  const gate = new Promise(done => { release = done })
  await requestsPage({ requests: async ({ query }) => {
    if (!query.model) return { body: { items: [requestRow()], total: 65 } }
    await gate
    return { status: 400, body: { error: 'synthetic rejection' } }
  } }, async ({ page, query, rows, open, settled }) => {
    const dialog = await open()
    await dialog.waitFor()
    assert.deepEqual(await query(() => page.evaluate(() => { location.hash = '#/requests?model=different' })), { ...FIRST_PAGE, model: 'different' })
    try {
      assert.equal(await dialog.count(), 0)
      assert.deepEqual(await rows(), [['正在读取请求日志…']])
      assert.equal(await page.locator('.pagination > span').textContent(), '第 1 页')
    } finally { release() }
    await settled()
    assert.equal(await page.getByRole('alert').textContent(), 'synthetic rejection')
    assert.match(await page.locator('[data-filter="model"]').textContent(), /different/)
    assert.deepEqual(await rows(), [])
    assert.equal(await page.locator('.pagination > span').textContent(), '第 1 页')
  })
})

test('invalid filters never reach the server and a draft submitted via refresh restarts paging', () => requestsPage({
  hash: '#/requests?key_id=abc', total: 65,
}, async ({ page, query, requests, settled, rows }) => {
  const panel = page.locator('.gw-pages-filters')
  assert.match(await page.getByRole('alert').textContent(), /key_id.*正整数 ID/)
  assert.equal(await panel.locator('[data-filter]').count(), 0)
  assert.equal(requests.some(request => request.path === '/requests'), false)
  assert.deepEqual(await query(() => panel.getByRole('button', { name: '清空' }).click()), FIRST_PAGE)
  await query(() => page.getByRole('button', { name: '下一页' }).click())
  await settled()
  await panel.locator('.gw-pages-filter-toggle').click()
  const status = labelled(panel, 'HTTP 状态')
  await status.fill('0')
  await panel.getByRole('button', { name: '应用筛选' }).click()
  assert.match(await page.getByRole('alert').textContent(), /HTTP 状态/)
  assert.equal(await panel.locator('[data-filter]').count(), 0)
  assert.equal(await page.locator('.pagination > span').textContent(), '共 65 条 · 第 2 / 3 页')
  assert.match((await rows())[0][1], /^alice/)
  assert.equal(requests.filter(request => request.path === '/requests').length, 2)
  await status.fill(' 429 ')
  assert.deepEqual(await query(() => page.getByRole('button', { name: '刷新' }).click()), { ...FIRST_PAGE, http_status: '429' })
  assert.equal(new URL(page.url()).hash, '#/requests?http_status=429')
}))

test('the detail dialog explains the outcome, reasoning path and every attempt', () => requestsPage({ rows: [reasoned] }, async ({ page, requests, open }) => {
  const count = requests.length
  const dialog = await open()
  const pairs = scope => dialog.locator(scope).evaluateAll(items => Object.fromEntries(items.map(item => [item.querySelector('dt').textContent, item.querySelector('dd').textContent])))
  assert.deepEqual(await pairs('.request-reasoning dl > div'), {
    下游请求: 'low', 'Key 强制': '是：max（模型设置）', 发送上游: 'high', 转换: 'max → high（Route 未声明 max，取最近档位）',
  })
  const tip = page.getByRole('tooltip')
  await dialog.locator('.request-reasoning .setting-help').hover()
  assert.match(await tip.innerText(), /不代表上游内部执行强度/)
  await page.keyboard.press('Escape')
  const evidence = dialog.locator('.attempt-reasoning').first()
  await evidence.locator('summary').click()
  await evidence.locator('.setting-help').hover()
  assert.match(await tip.innerText(), /不代表上游内部执行强度/)
  await page.keyboard.press('Escape')
  const facts = await pairs('.request-detail > dl > div')
  assert.equal(await dialog.locator('.request-detail > dl .setting-help').count(), 2)
  assert.equal(facts['响应方式'], '原生流式')
  assert.equal(facts['Token 入 / 出'], '1200 / 300')
  assert.equal(facts['费用'], '$0.00420000')
  const stream = await pairs('.request-result-section dl > div')
  assert.deepEqual([stream['首次有效进展'], stream['流式空闲阈值'], stream['收到响应头'], stream['收到协议结束标记']], ['420 ms', '300000 ms', '180 ms', '是'])
  const usage = await dialog.locator('.gw-pages-usage-detail').textContent()
  assert.match(usage, /缓存命中 800/)
  assert.match(usage, /service_tier · default/)
  assert.match(usage, /"prompt_tokens": 1200/)
  const attempts = dialog.locator('.diagnostic-attempt-list > li')
  assert.deepEqual(await attempts.locator('.attempt-heading').allTextContents(), ['route-beta尝试失败', 'route-alpha尝试完成最终请求记录'])
  assert.deepEqual(await attempts.locator('.reasoning-trace').allTextContents(), ['思考强度：请求 max · 发送上游 max', '思考强度：请求 max · 发送上游 high · max → high（Route 未声明 max，取最近档位）'])
  assert.equal(await attempts.first().locator('.provider-error-detail p').textContent(), 'quota exceeded')
  assert.equal(await dialog.locator('.request-prompt pre, .request-response pre').count(), 0)
  await dialog.locator('.request-prompt > summary').click()
  assert.equal(await dialog.locator('.request-prompt pre').textContent(), reasoned.prompt)
  await dialog.locator('.request-response > summary').click()
  assert.match(await dialog.locator('.request-response pre').textContent(), /synthetic answer/)
  assert.equal(requests.length, count) // built from the listed row
  await page.keyboard.press('Escape')
  assert.equal(await dialog.count(), 0)
}))

test('a running request is re-read every five seconds until it ends', async () => {
  let running = true
  await requestsPage({
    timers: 'manual',
    requests: () => ({ body: { items: [running ? runningRow({ started_at: '2026-12-20T10:28:30Z' }) : requestRow()], total: 1 } }),
  }, async ({ page, requests, rows, query }) => {
    assert.deepEqual((await rows())[0].slice(2, 5), ['——', '进行中', '已 90.0 s尚未结束'])
    assert.match((await rows())[0][TOKENS], /^—/)
    await page.clock.runFor(4900)
    assert.equal(requests.filter(request => request.path === '/requests').length, 1)
    await query(() => page.clock.runFor(200))
    await until(async () => assert.match((await rows())[0][4], /^已 95\.\d s/))
    // Still running, so it is read again; the interval starts once the previous answer arrived.
    running = false
    await query(() => page.clock.runFor(5000))
    await until(async () => assert.equal((await rows())[0][3], '成功HTTP 200'))
    const count = requests.filter(request => request.path === '/requests').length
    await page.clock.runFor(20_000)
    assert.equal(requests.filter(request => request.path === '/requests').length, count)
  })
})

test('a failed manual refresh does not stop re-reading a running request', () => {
  const replies = [{ items: [runningRow()] }, null, { items: [requestRow()] }]
  let reads = 0
  return requestsPage({
    timers: 'manual', requests: () => { const body = replies[Math.min(reads++, 2)]; return body ? { body } : { status: 500, body: { error: 'synthetic failure' } } },
  }, async ({ page, rows, query }) => {
    await page.clock.runFor(1500)
    await query(() => page.getByRole('button', { name: '刷新' }).click())
    await until(async () => assert.equal(await page.getByRole('alert').textContent(), 'synthetic failure'))
    assert.equal((await rows())[0][3], '进行中')
    assert.equal(await page.locator('.pagination > span').textContent(), '共 1 条 · 第 1 / 1 页')
    await query(() => page.clock.runFor(5000))
    await until(async () => assert.equal((await rows())[0][3], '成功HTTP 200'))
  })
})

test('a manual refresh replaces the due poll, and only a running result starts the next interval', async () => {
  for (const [refreshed, after] of [[requestRow(), 0], [runningRow(), 1]]) {
    const gate = Promise.withResolvers()
    let reads = 0
    await requestsPage({ timers: 'manual', requests: () => {
      if (++reads === 2) return gate.promise
      return { body: { items: [reads === 1 ? runningRow() : requestRow()] } }
    } }, async ({ page, rows, query, settled }) => {
      await page.clock.runFor(4600)
      await query(() => page.getByRole('button', { name: '刷新' }).click())
      await page.clock.runFor(10_000)
      gate.resolve({ body: { items: [refreshed] } })
      await settled()
      assert.equal(reads, 2)
      assert.equal((await rows())[0][3], after ? '进行中' : '成功HTTP 200')
      await page.clock.runFor(4999)
      assert.equal(reads, 2)
      if (after) await query(() => page.clock.runFor(1))
      await until(async () => assert.equal((await rows())[0][3], '成功HTTP 200'))
      await page.clock.runFor(20_000)
      await settled()
      assert.equal(reads, 2 + after)
      assert.equal(await page.getByRole('alert').count(), 0)
    })
  }
})

test('manual refresh cancels a stuck poll of the same query, even when its old answer would fail', async () => {
  for (const stale of [{ body: { items: [runningRow()] } }, { status: 500, body: { error: 'late failure' } }]) {
    const gate = Promise.withResolvers()
    let reads = 0
    await requestsPage({ timers: 'manual', requests: () => {
      if (++reads === 2) return gate.promise
      return { body: { items: [reads === 1 ? runningRow() : requestRow()] } }
    } }, async ({ page, rows, query, settled }) => {
      assert.deepEqual(await query(() => page.clock.runFor(5000)), FIRST_PAGE)
      const aborted = page.waitForEvent('requestfailed', request => request.url().includes('/api/requests?'))
      try {
        assert.deepEqual(await query(() => page.getByRole('button', { name: '刷新' }).click()), FIRST_PAGE)
        assert.match((await aborted).failure().errorText, /ABORTED/)
        await until(async () => assert.equal((await rows())[0][3], '成功HTTP 200'))
      } finally { gate.resolve(stale) }
      await page.clock.runFor(20_000)
      await settled()
      assert.equal(reads, 3)
      assert.equal((await rows())[0][3], '成功HTTP 200')
      assert.equal(await page.getByRole('alert').count(), 0)
    })
  }
})

test('a failed poll retries a transient error once and leaves manual recovery available', async () => {
  for (const [status, attempts] of [[503, 2], [400, 1]]) {
    let reads = 0
    await requestsPage({ timers: 'manual', requests: () => {
      if (++reads === 1) return { body: { items: [runningRow()] } }
      if (reads <= attempts + 1) return { status, body: { error: 'poll unavailable' } }
      return { body: { items: [requestRow()] } }
    } }, async ({ page, rows, query, settled }) => {
      for (let i = 0; i < attempts; i++) {
        await query(() => page.clock.runFor(5000))
        await settled()
        assert.equal((await rows())[0][3], '进行中')
        assert.equal(await page.getByRole('alert').textContent(), 'poll unavailable')
      }
      await page.clock.runFor(20_000)
      await settled()
      assert.equal(reads, 1 + attempts)
      await query(() => page.getByRole('button', { name: '刷新' }).click())
      await settled()
      assert.equal((await rows())[0][3], '成功HTTP 200')
      assert.equal(await page.getByRole('alert').count(), 0)
    })
  }
})

test('an invalid draft preserves the applied query, its polling and the validation error', async () => {
  let reads = 0
  await requestsPage({ hash: '#/requests?model=kept', timers: 'manual', requests: () => ({
    body: { items: [++reads === 1 ? runningRow() : requestRow()] },
  }) }, async ({ page, rows, query, settled }) => {
    const panel = page.locator('.gw-pages-filters')
    const status = labelled(panel, 'HTTP 状态')
    await status.fill('0')
    await panel.getByRole('button', { name: '应用筛选' }).click()
    assert.match(await page.getByRole('alert').textContent(), /HTTP 状态/)
    assert.equal(reads, 1)
    assert.deepEqual(await query(() => page.clock.runFor(5000)), { ...FIRST_PAGE, model: 'kept' })
    await settled()
    assert.equal((await rows())[0][3], '成功HTTP 200')
    assert.match(await page.getByRole('alert').textContent(), /HTTP 状态/)
    assert.equal(await status.inputValue(), '0')
    assert.equal(new URL(page.url()).hash, '#/requests?model=kept')
    await page.clock.runFor(20_000)
    assert.equal(reads, 2)
  })
})

test('an impossible date is reported instead of sent, and clearing the filters recovers', () => requestsPage({
  hash: '#/requests?from=0001-01-01T00%3A00%3A00Z',
}, async ({ page, rows, query, requests }) => {
  assert.equal(await page.getByRole('alert').textContent(), '时间格式无效，请检查日期和时间。')
  assert.equal(requests.some(request => request.path === '/requests'), false)
  await query(() => page.getByRole('button', { name: '清空' }).click())
  await until(async () => assert.equal((await rows())[0][3], '成功HTTP 200'))
  assert.equal(await page.getByRole('alert').count(), 0)
}))

test('a date typed with a five-digit year is reported, and a late answer to the previous query changes nothing', async () => {
  let release
  const gate = new Promise(done => { release = done })
  let reads = 0
  await requestsPage({ hash: '#/requests?from=2026-12-20T00:00:00.000Z', requests: async () => {
    reads += 1
    if (reads > 1) await gate
    return { body: { items: [requestRow({ key_name: reads > 1 ? 'late' : 'alice' })], total: 1 } }
  } }, async ({ page, rows, query, requests, settled }) => {
    const from = labelled(page.locator('.gw-pages-filters'), '开始时间')
    await from.fill('2026-12-20T08:00')
    await query(() => page.getByRole('button', { name: '刷新' }).click())
    await from.focus()
    await page.keyboard.type('122020266') // the test browser asks for the month and day first
    assert.equal(await from.inputValue(), '20266-12-20T08:00')
    await page.getByRole('button', { name: '应用筛选' }).click()
    const alert = page.getByRole('alert')
    await until(async () => assert.equal(await alert.textContent(), '时间格式无效，请检查日期和时间。'))
    release()
    await settled()
    assert.equal(await alert.textContent(), '时间格式无效，请检查日期和时间。')
    assert.match((await rows())[0][1], /^alice/)
    assert.equal(requests.filter(request => request.path === '/requests').length, 2)
  })
})

test('a dash is a valid route name, and a blank answer is kept as it was', () => requestsPage({
  rows: [requestRow({ route: '', provider: '', success: false, response: '\n\n  ', attempts: [attempt(), attempt({ ordinal: 2, route_alias: '—', provider_name: 'provider-two' })] })],
}, async ({ rows, open }) => {
  assert.equal((await rows())[0][2], '最后尝试 —provider-two')
  const dialog = await open()
  await dialog.locator('.request-response summary').click()
  assert.equal(await dialog.locator('.request-response pre').textContent(), '\n\n  ')
}))

test('leaving the page stops re-reading a running request', () => requestsPage({
  timers: 'manual', rows: [runningRow()],
}, async ({ page, requests }) => {
  await page.getByRole('navigation', { name: '主导航' }).getByRole('button', { name: 'API 探测' }).click()
  await page.getByRole('heading', { name: 'API 探测' }).waitFor()
  await page.clock.runFor(20_000)
  assert.equal(requests.filter(request => request.path === '/requests').length, 1)
}))

test('an empty result and a failed request are reported', async () => {
  await requestsPage({ rows: [] }, async ({ rows }) => assert.deepEqual(await rows(), [['当前筛选下没有请求记录。']]))
  await requestsPage({ requests: () => ({ status: 500, body: { error: { message: 'synthetic failure', code: 'internal_error' } } }) }, async ({ page }) => {
    assert.equal(await page.getByRole('alert').textContent(), 'synthetic failure')
  })
})

test('a hidden page suspends polls and resumes the applied page without submitting edits', async () => {
  const gate = Promise.withResolvers()
  let reads = 0
  await requestsPage({ hash: '#/requests?model=kept', timers: 'manual', requests: () => {
    if (++reads === 2) return gate.promise
    return { body: { items: [reads === 1 ? runningRow() : requestRow()] } }
  } }, async ({ page, rows, query, settled }) => {
    const hidden = value => page.evaluate(hidden => {
      Object.defineProperty(document, 'hidden', { configurable: true, value: hidden })
      document.dispatchEvent(new Event('visibilitychange'))
    }, value)
    const model = labelled(page.locator('.gw-pages-filters'), '模型')
    await model.fill('unsubmitted')
    await hidden(true)
    await page.clock.runFor(20_000)
    await settled()
    assert.equal(reads, 1)
    const expected = { ...FIRST_PAGE, model: 'kept' }
    assert.deepEqual(await query(() => hidden(false)), expected)
    const aborted = page.waitForEvent('requestfailed', request => request.url().includes('/api/requests?'))
    try {
      await hidden(true)
      assert.match((await aborted).failure().errorText, /ABORTED/)
      await page.clock.runFor(20_000)
      assert.equal(reads, 2)
      assert.deepEqual(await query(() => hidden(false)), expected)
      await until(async () => assert.equal((await rows())[0][3], '成功HTTP 200'))
    } finally { gate.resolve({ status: 503, body: { error: 'stale' } }) }
    await hidden(true)
    await hidden(false)
    await page.clock.runFor(20_000)
    await settled()
    assert.equal(reads, 3)
    assert.equal(await model.inputValue(), 'unsubmitted')
    assert.equal(await page.getByRole('alert').count(), 0)
  })
})

test('changing filters aborts a slow request and its late running result never schedules a poll', async () => {
  const gate = Promise.withResolvers()
  await requestsPage({ timers: 'manual', requests: ({ query }) => query.model === 'slow'
    ? gate.promise : { body: { items: [requestRow({ key_name: query.model ?? 'first' })] } },
  }, async ({ page, rows, requests, query, settled }) => {
    const change = model => query(() => page.evaluate(name => { location.hash = '#/requests?model=' + name }, model))
    assert.deepEqual(await change('slow'), { ...FIRST_PAGE, model: 'slow' })
    const aborted = page.waitForEvent('requestfailed', request => request.url().includes('model=slow'))
    try {
      assert.deepEqual(await change('latest'), { ...FIRST_PAGE, model: 'latest' })
      assert.match((await aborted).failure().errorText, /ABORTED/)
      await until(async () => assert.match((await rows())[0][1], /^latest/))
    } finally { gate.resolve({ body: { items: [runningRow()] } }) }
    await page.clock.runFor(20_000)
    await settled()
    assert.equal(requests.filter(request => request.path === '/requests').length, 3)
    assert.match((await rows())[0][1], /^latest/)
    assert.equal(await page.getByRole('alert').count(), 0)
  })
})

test('an invalid draft and a failed background read stay visible together after the retry stops', async () => {
  let reads = 0
  await requestsPage({ hash: '#/requests?model=kept', timers: 'manual', requests: () => {
    if (++reads === 1) return { body: { items: [runningRow()] } }
    if (reads <= 3) return { status: 503, body: { error: 'poll unavailable' } }
    return { body: { items: [requestRow()] } }
  } }, async ({ page, query, rows, settled }) => {
    const panel = page.locator('.gw-pages-filters')
    const status = labelled(panel, 'HTTP 状态')
    await status.fill('0')
    await panel.getByRole('button', { name: '应用筛选' }).click()
    const alert = page.getByRole('alert')
    assert.match(await alert.textContent(), /HTTP 状态/)
    const expected = { ...FIRST_PAGE, model: 'kept' }
    for (let i = 0; i < 2; i++) {
      assert.deepEqual(await query(() => page.clock.runFor(5000)), expected)
      await settled()
      assert.match(await alert.textContent(), /HTTP 状态/)
      assert.match(await alert.textContent(), /poll unavailable/)
    }
    await page.clock.runFor(20_000)
    await settled()
    assert.equal(reads, 3)
    assert.equal((await rows())[0][3], '进行中')
    assert.equal(await status.inputValue(), '0')
    assert.equal(new URL(page.url()).hash, '#/requests?model=kept')
    assert.match(await alert.textContent(), /HTTP 状态/)
    assert.match(await alert.textContent(), /poll unavailable/)
    await status.fill('')
    assert.deepEqual(await query(() => page.getByRole('button', { name: '刷新' }).click()), expected)
    await settled()
    assert.equal(await alert.count(), 0)
    assert.equal((await rows())[0][3], '成功HTTP 200')
  })
})

test('polls update an open detail by ID, keeping expansions and edits through row changes', async () => {
  const selected = { id: 'selected', key_name: 'chosen', prompt: 'synthetic prompt' }
  const other = { id: 'different', key_name: 'other' }
  const replies = [
    [runningRow(selected)],
    [runningRow(other), requestRow({ ...selected, response: 'chosen answer' })],
    [requestRow({ ...other, response: 'different answer' })],
  ]
  let reads = 0
  await requestsPage({ timers: 'manual', hash: '#/requests?model=kept', requests: () => ({
    body: { items: replies[reads++] },
  }) }, async ({ page, rows, query, settled, open }) => {
    const model = labelled(page.locator('.gw-pages-filters'), '模型')
    await model.fill('unsubmitted')
    const dialog = await open()
    const outcome = dialog.locator('.request-result-section .request-outcome')
    const description = dialog.locator('.request-result-section > .diagnostic-note')
    assert.equal(await outcome.textContent(), '进行中')
    assert.match(await description.textContent(), /仍在处理/)
    const answer = dialog.locator('.debug-block.request-response')
    await answer.locator('summary').click()
    assert.equal(await answer.evaluate(element => element.open), true)
    for (let i = 0; i < 2; i++) {
      assert.deepEqual(await query(() => page.clock.runFor(5000)), { ...FIRST_PAGE, model: 'kept' })
      await settled()
      assert.equal(await outcome.textContent(), '成功')
      assert.match(await description.textContent(), /结果为成功/)
      assert.equal(await answer.evaluate(element => element.open), true)
      assert.equal(await answer.locator('pre').textContent(), 'chosen answer')
      assert.match(await dialog.locator('.request-detail > dl').textContent(), /chosen/)
      assert.equal(await model.inputValue(), 'unsubmitted')
    }
    assert.equal((await rows()).length, 1)
    assert.match((await rows())[0][1], /^other/)
    await page.keyboard.press('Escape')
    assert.equal(await dialog.count(), 0)
    await page.clock.runFor(20_000)
    await settled()
    assert.equal(reads, 3)
  })
})

test('an interrupted request explains the missing result in its detail dialog', () => requestsPage({
  rows: [runningRow({ state: 'interrupted' })],
}, async ({ open }) => {
  const dialog = await open()
  assert.equal(await dialog.locator('.request-result-section .request-outcome').textContent(), '已中断')
  assert.match(await dialog.locator('.request-result-section > .diagnostic-note').textContent(), /网关在这次请求结束前重启/)
}))

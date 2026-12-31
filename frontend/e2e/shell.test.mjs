// Behaviour of the shipped application shell: login, navigation, status, Dashboard, API probe and
// the narrow layout.
import assert from 'node:assert/strict'
import { after, before, test } from 'node:test'
import { alert, group, health, key, list, NOW, paidRoute, provider, requestRow, runningRow, route } from './admin.fixture.mjs'
import { clearedCookies, labelled, launch, sentBy, sessionCookies, until, withConsole } from './harness.mjs'
import { usageResponse } from './usage.fixture.mjs'

let browser
before(async () => { browser = await launch() })
after(() => browser?.close())

const days = counts => counts.map((requests, i) => ({ day: `2026-12-${14 + i}`, requests, input_tokens: requests * 10, output_tokens: requests * 5 }))
const dashboard = (values = {}) => ({
  today_requests: 120, today_running: 2, running: 3, today_finished: 118, today_successes: 112, today_incomplete: 6, today_success_rate: 112 / 118,
  today_input_tokens: 1_500_000, today_output_tokens: 90_000, today_cost_nano: 4_250_000_000, unknown_cost_requests: 3,
  provider_count: 2, route_count: 3, group_count: 1, key_count: 4,
  days: days([0, 0, 0, 0, 0, 60, 120]), group_total: 4,
  group_share: [{ label: 'general-chat', value: 3 }, { label: 'backup', value: 1 }], route_usage: [{ label: 'route-alpha', value: 90 }],
  recent: { items: [requestRow(), runningRow({ id: 'req-2' })], total: 2 }, ...values,
})
const api = (values = {}) => ({
  'GET /dashboard': () => ({ body: dashboard() }), 'GET /route-health': () => ({ body: { items: [health()], alerts: [] } }), 'GET /routes': list(route()), 'GET /providers': list(provider()),
  'GET /model-groups': list(group({ routes: [route()] })), 'GET /keys': list(key()), 'GET /keys/reasoning-models': list(), 'GET /requests': () => ({ body: { items: [requestRow()], total: 1 } }),
  'GET /settings': () => ({ body: { revision: 's-1', timeouts: { connect: 10, failover_after: 120, max_duration: 0, stream_idle: 300, request_body: 120 }, retention: { metadata_days: 365 }, allow_private_upstreams: false } }), 'GET /usage': ({ query }) => ({ body: usageResponse(query) }), ...values,
})
const open = (options, body) => withConsole(browser, { hash: '#/dashboard', now: NOW, ...options, routes: api(options.api) }, ({ page, requests }) => body({
  page, requests, sent: (match, action) => sentBy(requests, match, action), nav: name => page.getByRole('navigation', { name: '主导航' }).getByRole('button', { name, exact: true }),
}))

test('signing in opens the page asked for, and signing out returns to the login page', () => {
  let signedIn = false
  return open({
    hash: '#/keys', signedIn: false, api: {
      'GET /auth/session': () => signedIn ? { body: { username: 'admin', must_change_password: true } } : { status: 401, body: { error: 'authentication required' } },
      'POST /auth/login': ({ body }) => body.password === 'right' ? { headers: { 'Set-Cookie': sessionCookies }, body: { username: 'admin', must_change_password: true, expires_at: '2027-01-19T10:30:00Z' } } : { status: 401, body: { error: 'invalid username or password' } },
      'POST /auth/logout': () => { signedIn = false; return { status: 204, headers: { 'Set-Cookie': clearedCookies } } },
    },
  }, async ({ page, sent }) => {
    const submit = page.getByRole('button', { name: '进入控制台' })
    await page.getByLabel('管理员密码', { exact: true }).fill('wrong')
    await sent('POST /auth/login', () => submit.click())
    await until(async () => assert.equal(await page.getByRole('alert').textContent(), 'invalid username or password'))
    await page.getByLabel('管理员密码', { exact: true }).fill('right')
    signedIn = true
    assert.deepEqual((await sent('POST /auth/login', () => submit.click())).body, { username: 'admin', password: 'right' })
    await page.getByRole('heading', { name: '下游 API Keys' }).waitFor()
    await page.getByRole('button', { name: '前往账号设置' }).click()
    await page.getByRole('heading', { name: '管理员账号' }).waitFor()
    await sent('POST /auth/logout', () => page.getByRole('button', { name: '退出' }).click())
    await submit.waitFor()
    await page.reload()
    await submit.waitFor()
  })
})

test('a session that expires during use returns to the login page', () => {
  let expired = false
  return open({ api: { 'GET /keys': () => expired ? { status: 401, body: { error: 'session expired' } } : { body: { items: [] } } } }, async ({ page, nav }) => {
    await nav('API Keys').waitFor()
    expired = true
    await nav('API Keys').click()
    await page.getByRole('button', { name: '进入控制台' }).waitFor()
  })
})

test('every page opens from the navigation without a rendering error', () => open({ hash: '#/unknown-page' }, async ({ page, nav }) => {
  await page.getByRole('heading', { name: '网关概览' }).waitFor()
  assert.equal(await page.evaluate(() => window.location.hash), '#/dashboard')
  for (const [name, hash, heading] of [
    ['Providers', 'providers', '上游 Providers'], ['Routes / Models', 'routes', 'Routes / Models'], ['Model Groups', 'groups', 'Model Groups'], ['API Keys', 'keys', '下游 API Keys'],
    ['API 探测', 'probe', 'API 探测'], ['Playground', 'playground', 'Playground'], ['请求日志', 'requests', '请求日志'], ['使用统计', 'usage', '使用统计'], ['设置', 'settings', '设置'], ['Dashboard', 'dashboard', '网关概览'],
  ]) {
    await nav(name).click()
    await page.getByRole('heading', { name: heading, level: 1 }).waitFor()
    assert.match(await page.evaluate(() => window.location.hash), new RegExp(`^#/${hash}`))
    assert.equal(await nav(name).getAttribute('class'), 'active')
  }
}))

test('the sidebar reports connection loss and recovery once a minute', () => {
  let online = true
  return open({ timers: 'manual', api: { 'GET /system/status': () => online ? { body: {} } : { status: 503, body: { error: 'unavailable' } } } }, async ({ page, sent }) => {
    const status = page.locator('.sidebar__footer')
    await until(async () => assert.equal(await status.textContent(), 'Gateway online'))
    online = false
    await sent('GET /system/status', () => page.clock.runFor(60_000))
    await until(async () => assert.equal(await status.textContent(), '连接异常'))
    online = true
    await sent('GET /system/status', () => page.clock.runFor(60_000))
    await until(async () => assert.equal(await status.textContent(), 'Gateway online'))
  })
})

test('the dashboard shows totals, shares, recent requests and what needs attention', () => open({
  api: {
    'GET /route-health': () => ({ body: { items: [health({ cooldown_until: '2026-12-20T11:00:00Z', cooldown_reason: 'auth' })], alerts: [alert(), alert({ id: 2, closed_at: '2026-12-20T09:00:00Z' })] } }),
    'GET /providers': list(provider({ last_sync_error: 'synthetic catalog failure' })),
  },
}, async ({ page }) => {
  await page.locator('.gw-pages-attention').waitFor()
  assert.deepEqual(await page.locator('.metric-card').allTextContents(), [
    '今日请求 · 2 次进行中120严格完成率 94.9% · 6 次未完整结束', '今日输入 Token1,500,000', '今日输出 Token90,000', '今日费用$4.2500003 次成功请求费用未知',
  ])
  assert.deepEqual(await page.locator('.compact-stats > div').allTextContents(), ['供应商2', '已启用线路3', '已启用模型组1', '已启用密钥4'])
  assert.deepEqual(await page.locator('.bar-chart__item').allTextContents(), ['012-14', '012-15', '012-16', '012-17', '012-18', '6012-19', '12012-20'])
  assert.deepEqual(await page.locator('.bar-chart__track i').evaluateAll(bars => bars.map(bar => bar.style.height)), ['50%', '100%'])
  const day = page.locator('.bar-chart__item').last()
  await day.press('Enter')
  assert.equal(await day.getAttribute('aria-pressed'), 'true')
  assert.match(await page.locator('.day-summary').innerText(), /1,?200/)
  await day.click()
  assert.equal(await day.getAttribute('aria-pressed'), 'false')
  assert.deepEqual(await page.locator('.group-share-list > div').allTextContents(), ['general-chat75.0%', 'backup25.0%'])
  assert.deepEqual(await page.locator('.gw-pages-attention h2, .gw-pages-attention li').allTextContents(), [
    '需要关注 · 3 项', 'provider-one / upstream-alpha实际调用持续失败 · 12/20 16:00 · 15 / 20 次尝试失败', 'route-alpha冷却中至 19:00 · 上游鉴权失败', 'provider-onesynthetic catalog failure',
  ])
  assert.deepEqual(await page.locator('main tbody tr').evaluateAll(rows => rows.map(row => [...row.cells].map(cell => cell.textContent))), [
    ['12/20 18:00', 'alice', 'general-chat', 'route-alpha', '成功HTTP 200', '1.50 s'], ['12/20 18:00', 'alice', 'general-chat', '—', '进行中', '已 1800.0 s'],
  ])
}))

test('a low completion rate is marked, and a failed health read leaves the dashboard usable', () => open({
  api: { 'GET /dashboard': () => ({ body: dashboard({ today_requests: 10, today_running: 5, running: 6, today_finished: 5, today_successes: 4, today_incomplete: 1, today_success_rate: 0.8 }) }), 'GET /route-health': () => ({ status: 500, body: { error: 'synthetic failure' } }) },
}, async ({ page, requests }) => {
  await until(async () => assert.equal(await page.locator('.metric-card .gw-pages-warning').textContent(), '严格完成率 80.0% · 1 次未完整结束'))
  await until(() => assert.ok(requests.some(request => request.path === '/route-health')))
  assert.equal(await page.locator('.form-error').count(), 0)
  assert.equal(await page.locator('.gw-pages-attention').count(), 0)
  await page.locator('.attention-warning').filter({ hasText: /线路健康/ }).waitFor()
}))

test('a malformed health report warns without resurrecting potentially acknowledged sync failures', () => open({
  api: {
    'GET /route-health': () => ({ body: { items: [], alerts: {} } }),
    'GET /providers': list(provider({ last_sync_error: 'catalog offline' })),
  },
}, async ({ page }) => {
  await page.locator('.attention-warning').waitFor()
  assert.equal(await page.locator('.gw-pages-attention').count(), 0)
  assert.doesNotMatch(await page.locator('main').innerText(), /catalog offline/)
}))

test('running across midnight links to all live requests without polling the dashboard', () => {
  const today = Array.from({ length: 4 }, (_, i) => runningRow({ id: `live-${i}` }))
  const items = [...today, runningRow({ id: 'yesterday', key_name: 'overnight', started_at: '2026-12-19T15:59:59Z' })]
  return open({ timers: 'manual', api: {
    'GET /dashboard': () => ({ body: dashboard({
      today_requests: 4, today_running: 4, running: 5, today_finished: 0, today_successes: 0, today_incomplete: 0, today_success_rate: null,
      today_cost_nano: null, unknown_cost_requests: 0, recent: { items, total: items.length },
    }) }),
    'GET /requests': () => ({ body: { items, total: items.length } }),
  } }, async ({ page, requests, sent }) => {
    const link = page.getByRole('link', { name: '全局进行中 5' })
    await link.waitFor()
    assert.equal(await page.locator('.metric-card').first().textContent(), '今日请求 · 4 次进行中4严格完成率 — · 暂无已结束请求')
    assert.equal(await page.locator('.metric-card .gw-pages-warning').count(), 0)
    await page.clock.runFor(60_000)
    assert.equal(requests.filter(request => request.path === '/dashboard').length, 1)
    assert.equal(await link.getAttribute('href'), '#/requests?outcome=running')
    const { query } = await sent('GET /requests', () => link.click())
    assert.deepEqual(query, { limit: '30', offset: '0', outcome: 'running' })
    await page.locator('.gw-req-row').getByText('overnight', { exact: true }).waitFor()
    assert.equal(await page.locator('.gw-req-row').count(), 5)
  })
})

test('the last running request leaving the dashboard filter keeps a clearly marked snapshot', () => {
  const selected = runningRow({ id: 'last-live', key_name: 'last-key' })
  let reads = 0
  return open({ timers: 'manual', api: {
    'GET /dashboard': () => ({ body: dashboard({ running: 1, today_running: 1, today_requests: 119, recent: { items: [selected], total: 1 } }) }),
    'GET /requests': () => ({ body: ++reads === 1 ? { items: [selected], total: 1 } : { items: [], total: 0 } }),
  } }, async ({ page, sent }) => {
    const expected = { limit: '30', offset: '0', outcome: 'running' }
    const link = page.getByRole('link', { name: '全局进行中 1', exact: true })
    assert.deepEqual((await sent('GET /requests', () => link.click())).query, expected)
    assert.equal(new URL(page.url()).hash, '#/requests?outcome=running')
    await page.locator('.gw-req-row').getByRole('button', { name: '查看' }).click()
    const dialog = page.getByRole('dialog', { name: '请求详情' })
    const snapshot = dialog.getByText('该请求已不在当前页，以下是上次读取的状态。', { exact: true })
    assert.match(await dialog.textContent(), /仍在处理/)
    assert.equal(await snapshot.count(), 0)
    assert.deepEqual((await sent('GET /requests', () => page.clock.runFor(5000))).query, expected)
    await snapshot.waitFor()
    assert.equal(await page.locator('.gw-pages-requests tbody').textContent(), '当前筛选下没有请求记录。')
    assert.match(await dialog.textContent(), /last-live/)
    assert.equal(await dialog.locator('.request-result-section .request-outcome').textContent(), '进行中')
    assert.doesNotMatch(await dialog.textContent(), /仍在处理|结果为成功/)
    await page.clock.runFor(20_000)
    assert.equal(reads, 2)
    assert.equal(await snapshot.isVisible(), true)
    await page.keyboard.press('Escape')
    assert.equal(await dialog.count(), 0)
  })
})

test('an empty week has no bars or false warnings, and refresh shows interruptions and the full group denominator', () => {
  let empty = true
  return open({ api: {
    'GET /dashboard': () => ({ body: empty ? dashboard({
      today_requests: 0, today_running: 0, running: 0, today_finished: 0, today_successes: 0, today_incomplete: 0, today_success_rate: null,
      today_input_tokens: 0, today_output_tokens: 0, today_cost_nano: null, unknown_cost_requests: 0,
      days: days([0, 0, 0, 0, 0, 0, 0]), group_total: 0, group_share: [], route_usage: [], recent: { items: [], total: 0 },
    }) : dashboard({
      today_requests: 1, today_running: 0, running: 0, today_finished: 1, today_successes: 0, today_incomplete: 1, today_success_rate: 0,
      route_usage: Array.from({ length: 7 }, (_, i) => ({ label: 'route-' + i, value: 1 })),
      group_share: Array.from({ length: 20 }, (_, i) => ({ label: `model-${i}`, value: 1 })), group_total: 25,
      recent: { items: [runningRow({ state: 'interrupted' })], total: 1 },
    }) }),
  } }, async ({ page, sent }) => {
    await page.getByText('还没有可绘制的请求数据。').waitFor()
    assert.equal(await page.locator('.bar-chart, .metric-card .gw-pages-warning').count(), 0)
    assert.equal(await page.locator('.metric-card').first().textContent(), '今日请求 · 0 次进行中0严格完成率 — · 暂无已结束请求')
    empty = false
    await sent('GET /dashboard', () => page.getByRole('button', { name: '刷新数据' }).click())
    await page.getByText('已中断', { exact: true }).waitFor()
    assert.equal(await page.locator('main tbody td').last().textContent(), '—')
    assert.equal(await page.locator('.metric-card .gw-pages-warning').textContent(), '严格完成率 0.0% · 1 次未完整结束')
    for (const [label, count, basis] of [['近七天组内调用占比', 7, /所有现有模型组/], ['近七天实际路由使用', 6, /别名分开统计/]]) {
      await page.getByRole('heading', { name: label + ' · 前 ' + count }).waitFor()
      const help = page.getByRole('button', { name: '了解' + label })
      await help.scrollIntoViewIfNeeded()
      await help.press('Enter')
      assert.match(await page.getByRole('tooltip').innerText(), basis)
      await page.keyboard.press('Escape')
    }
    assert.deepEqual(await page.locator('.group-share-list strong').allTextContents(), Array(7).fill('4.0%'))
  })
})

const probed = {
  credentials_persisted: false,
  attempts: [
    { protocol: 'openai', success: false, http_status: 404, error: 'not found', duration_ms: 20 },
    {
      protocol: 'gemini', success: true, http_status: 200, duration_ms: 40, models: ['model-a', 'model-b'], model_details: [{ id: 'model-a', metadata: { context: 1 } }, { id: 'model-b' }],
      requested_model: 'model-a', requested_model_found: true,
    },
  ],
}
const probePage = (reply, body, more = {}) => open({ hash: '#/probe', api: { 'POST /tools/probe': reply, ...more } }, async t => {
  const field = name => labelled(t.page.locator('.tool-form-panel'), name)
  await field('Base URL').fill('https://two.invalid/v1')
  await field('API Key').fill('synthetic-key')
  await field('模型名称').fill('model-a')
  await body({ ...t, field, start: t.page.getByRole('button', { name: '开始探测' }) })
})

test('probing detects the protocol, shows the catalogue and saves a provider', () => probePage(() => ({ body: probed }), async ({ page, sent, start }) => {
  assert.deepEqual((await sent('POST /tools/probe', () => start.click())).body, { base_url: 'https://two.invalid/v1', api_key: 'synthetic-key', model: 'model-a', protocol: 'auto', preset_id: '' })
  const result = page.locator('.probe-result')
  await until(async () => assert.equal(await result.locator('h2').textContent(), '模型目录读取成功'))
  assert.deepEqual(await result.locator('.detail-grid dd').allTextContents(), ['gemini', '200', '2'])
  assert.deepEqual(await result.locator('.model-chip-list code').allTextContents(), ['model-a', 'model-b'])
  assert.equal(await result.locator('.balance-metric-grid').count(), 0)
  await result.getByRole('button', { name: '保存为 Provider' }).click()
  const { body } = await sent('POST /providers', () => page.getByRole('button', { name: '保存 Provider' }).click())
  assert.deepEqual(body, { name: 'two.invalid', protocol: 'gemini', base_url: 'https://two.invalid/v1', api_key: 'synthetic-key', model: 'model-a', note: '由 API 探测工具保存', auto_sync: true })
}, { 'POST /providers': () => ({ status: 201, body: {} }) }))

test('a dialog left open on a page in the background neither reacts nor locks the page', () => probePage(() => ({ body: probed }), async ({ page, sent, start }) => {
  await sent('POST /tools/probe', () => start.click())
  await page.getByRole('button', { name: '保存为 Provider' }).click()
  const note = labelled(page.getByRole('dialog'), '备注')
  await note.fill('changed')
  const go = hash => page.evaluate(value => { location.hash = value }, hash)
  const locked = () => page.evaluate(() => document.body.classList.contains('modal-open'))
  await go('#/requests')
  await page.getByRole('button', { name: '查看' }).click()
  const detail = page.getByRole('dialog', { name: '请求详情' })
  await detail.waitFor()
  assert.equal(await locked(), true)
  await page.keyboard.press('Escape')
  await detail.waitFor({ state: 'detached' })
  assert.equal(await locked(), false)
  await go('#/probe')
  await until(async () => assert.equal(await note.inputValue(), 'changed'))
  assert.equal(await locked(), true)
  await page.keyboard.press('Escape')
  assert.equal(await note.count(), 1)
}))

// Only presets with a documented balance endpoint return account data.
test('a preset with a balance endpoint shows the balance', () => probePage(() => ({ body: { credentials_persisted: false, attempts: [{
  protocol: 'openai', success: true, http_status: 200, duration_ms: 40, models: ['model-a'], model_details: [{ id: 'model-a' }], requested_model: 'model-a', requested_model_found: true,
  account: { supported: true, success: true, endpoint: 'https://api.deepseek.com/user/balance', http_status: 200, data: { is_available: true, balance_infos: [{ currency: 'CNY', total_balance: '110.00', granted_balance: '10.00', topped_up_balance: '100.00' }] } },
}] } }), async ({ page, field, sent, start }) => {
  await field('URL 预设').selectOption({ label: 'DeepSeek 官方' })
  const { body } = await sent('POST /tools/probe', () => start.click())
  assert.deepEqual([body.preset_id, body.protocol, body.base_url], ['deepseek', 'openai', 'https://api.deepseek.com'])
  await until(async () => assert.deepEqual(await page.locator('.balance-metric-grid > div').allTextContents(), ['总余额110.00CNY', '充值余额100.00CNY', '赠送余额10.00CNY']))
}))

// The page looks for a result in the frame after a change.
const nextFrames = page => page.evaluate(() => new Promise(done => requestAnimationFrame(() => requestAnimationFrame(done))))

test('a probe result read on a wide window scrolls into view when the menu is opened on a narrow one', () => probePage(() => ({ body: probed }), async ({ page, sent, start }) => {
  await sent('POST /tools/probe', () => start.click())
  const panel = page.locator('.probe-result')
  await panel.locator('h2').waitFor()
  await nextFrames(page)
  await page.setViewportSize({ width: 390, height: 844 })
  const top = () => panel.evaluate(element => element.getBoundingClientRect().top)
  const before = await top()
  await page.getByRole('button', { name: '打开导航' }).click()
  await until(async () => assert.ok(await top() < before - 100))
}))

test('a probe result scrolls into view once its page is reopened on a narrow window, unless it was discarded', async () => {
  for (const discarded of [false, true]) {
    await probePage(() => ({ body: probed }), async ({ page, sent, start, field, nav }) => {
      await sent('POST /tools/probe', () => start.click())
      const panel = page.locator('.probe-result')
      await panel.locator('h2').waitFor()
      if (discarded) await field('Base URL').fill('https://three.invalid/v1')
      await nextFrames(page)
      await nav('Model Groups').click()
      await page.getByRole('heading', { name: 'Model Groups' }).waitFor()
      await page.setViewportSize({ width: 1040, height: 500 })
      await nav('API 探测').click()
      await page.getByRole('heading', { name: 'API 探测', exact: true }).waitFor()
      const scrolled = () => page.evaluate(() => scrollY)
      if (discarded) {
        await page.waitForTimeout(300)
        assert.equal(await scrolled(), 0)
      } else await until(async () => assert.ok(await scrolled() > 100))
    })
  }
})

test('a probe can be stopped, and changing its input discards the result', () => {
  let release
  const gate = new Promise(done => { release = done })
  let first = true
  return probePage(async () => {
    if (first) { first = false; await gate }
    return { body: probed }
  }, async ({ page, sent, start, field }) => {
    await sent('POST /tools/probe', () => start.click())
    const cancelled = page.waitForEvent('requestfailed', request => request.url().endsWith('/tools/probe'))
    await page.getByRole('button', { name: '终止探测' }).click()
    assert.equal((await cancelled).failure().errorText, 'net::ERR_ABORTED')
    assert.equal(await page.getByRole('alert').textContent(), '探测已终止，可以立即修改参数或开始下一次探测。')
    release()
    await sent('POST /tools/probe', () => start.click())
    await page.locator('.probe-result h2').waitFor()
    await field('Base URL').fill('https://three.invalid/v1')
    await until(async () => assert.equal(await page.locator('.probe-result .empty-panel').count(), 1))
  })
})

test('on a phone, tables become labelled cards, nothing overflows and the menu closes after use', () => open({
  hash: '#/requests', viewport: { width: 390, height: 844 }, api: { 'GET /routes': list(paidRoute({ route_alias: 'a-rather-long-route-alias-for-a-phone' })) },
}, async ({ page, nav }) => {
  const cards = async (labels) => {
    await until(async () => {
      assert.equal(await page.locator('main .table-wrap.gw-cards').count(), 1)
      assert.deepEqual(await page.locator('main .gw-cards tbody tr').first().evaluate(row => [...row.cells].map(cell => cell.dataset.label)), labels)
    })
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), 390)
  }
  await cards(['时间', 'Key / 模型', '实际 Route', '结果', '耗时 / TTFT', 'Tokens 入 / 出', '费用', '思考强度', '详情'])
  const sidebar = page.locator('.sidebar')
  assert.doesNotMatch(await sidebar.getAttribute('class'), /sidebar--open/)
  await page.getByRole('button', { name: '打开导航' }).click()
  assert.match(await sidebar.getAttribute('class'), /sidebar--open/)
  await nav('Routes / Models').click()
  await page.locator('.gw-route-cell').waitFor()
  assert.doesNotMatch(await sidebar.getAttribute('class'), /sidebar--open/)
  await cards(['Route / Provider · 上游模型', '状态', '上下文', '价格 In / Out（每 1M）', '能力', '操作'])
  await page.setViewportSize({ width: 1440, height: 1000 })
  await until(async () => assert.equal(await page.locator('main .table-wrap.gw-cards').count(), 0))
}))

for (const [hash, paths] of [
  ['#/dashboard', ['/dashboard']],
  ['#/dashboard', ['/route-health', '/routes', '/providers']],
  ['#/usage', ['/usage']],
  ['#/requests', ['/requests', '/keys', '/model-groups', '/routes', '/providers']],
]) {
  test('leaving ' + hash + ' aborts the pending reads for ' + paths.join(', '), async () => {
    const gate = Promise.withResolvers()
    const api = Object.fromEntries(paths.map(path => ['GET ' + path, () => gate.promise]))
    await open({ hash, timers: 'manual', api }, async ({ page, requests, nav }) => {
      await until(() => assert.ok(paths.every(path => requests.some(request => request.path === path))))
      const failures = []
      page.on('requestfailed', request => {
        if (request.failure().errorText.includes('ABORTED')) failures.push(new URL(request.url()).pathname)
      })
      try {
        await nav('API 探测').click()
        await page.getByRole('heading', { name: 'API 探测' }).waitFor()
        await until(() => assert.deepEqual([...failures].sort(), paths.map(path => '/admin/api' + path).sort()))
      } finally { gate.resolve({ status: 503, body: { error: 'discarded' } }) }
      await page.clock.runFor(20_000)
      for (const path of paths) assert.equal(requests.filter(request => request.path === path).length, 1)
      assert.equal(await page.getByRole('alert').count(), 0)
    })
  })
}

test('new dashboard data cancels the previous pending attention report', async () => {
  const gate = Promise.withResolvers()
  let reads = 0
  await open({ api: {
    'GET /route-health': () => ++reads === 1 ? gate.promise : { body: { items: [], alerts: [alert()] } },
  } }, async ({ page, requests, sent }) => {
    await until(() => assert.equal(reads, 1))
    const aborted = page.waitForEvent('requestfailed', request => new URL(request.url()).pathname === '/admin/api/route-health')
    try {
      await sent('GET /dashboard', () => page.getByRole('button', { name: '刷新数据' }).click())
      assert.match((await aborted).failure().errorText, /ABORTED/)
      await page.locator('.gw-pages-attention').waitFor()
    } finally { gate.resolve({ body: { items: [], alerts: [] } }) }
    assert.equal(reads, 2)
    assert.equal(requests.filter(request => request.path === '/dashboard').length, 2)
    assert.equal(await page.locator('.gw-pages-attention h2').textContent(), '需要关注 · 1 项')
    assert.equal(await page.getByRole('alert').count(), 0)
  })
})

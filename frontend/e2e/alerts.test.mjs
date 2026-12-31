import assert from 'node:assert/strict'
import { after, before, test } from 'node:test'
import { alert, health, list, NOW, provider, route } from './admin.fixture.mjs'
import { launch, sentBy, until, withConsole } from './harness.mjs'

let browser
before(async () => { browser = await launch() })
after(() => browser?.close())
const ack = 'POST /route-health/acknowledge'
const btn = (page, name) => page.getByRole('button', { name, exact: true })
const issue = (id = 7) => alert({ id, ack_token: 'route:' + id + ':rev' })
const sync = { provider_id: 31, provider_name: 'provider-one', last_sync_error: 'synthetic sync error', ack_token: 'provider:31:10' }
function open(hash, current, body, options = {}) {
  return withConsole(browser, { hash, now: NOW, ...options, routes: {
    'GET /dashboard': () => ({ body: { today_requests: 0, recent: { items: [] }, days: [], group_share: [], route_usage: [] } }),
    'GET /routes': list(route({ id: 22, route_alias: 'route-alpha-2' }), route({ route_alias: 'renamed' })),
    'GET /providers': list(provider({ id: 33, name: 'provider-one-b' }), provider({ name: 'renamed', last_sync_error: 'old sync failure' })),
    'GET /route-health': current,
    ...options.routes,
  } }, body)
}

for (const [pageName, path, target] of [['routes', 'routes?id=21', 'route-21'], ['providers', 'providers?id=31', 'provider-31']]) {
  test('dashboard opens the existing ' + pageName + ' list at the correct record after rename', () => open(
    '#/dashboard', () => ({ body: { items: [], alerts: [issue()], provider_alerts: [sync] } }),
    async ({ page, requests, settled }) => {
      const link = page.locator('.gw-pages-attention-list a[href="#/' + path + '"]')
      const block = page.locator('.gw-pages-attention')
      await link.waitFor()
      assert.equal(await block.locator('nav, [role=tab], [role=tabpanel], a[href="#/routes"], a[href="#/providers"]').count(), 0)
      await link.click()
      await page.locator('#' + target + '.is-target').waitFor()
      assert.equal(new URL(page.url()).hash, '#/' + path)
      assert.match(await page.locator('#' + target).innerText(), /renamed/)
      assert.equal(await page.getByRole('dialog').count(), 0)
      await page.evaluate(name => { location.hash = '#/' + name + '?id=99999' }, pageName)
      await page.locator('.target-missing').waitFor()
      assert.equal(await page.locator('tr.is-target').count(), 0)
      await settled()
      assert.ok(requests.some(r => r.path === '/route-health' && r.query.active === '1'))
    }, { viewport: { width: 390, height: 844 } }))
}

test('dashboard alert names use body text until hover or keyboard focus', () => open(
  '#/dashboard', () => ({ body: { items: [], alerts: [issue()], provider_alerts: [sync] } }),
  async ({ page }) => {
    const rows = page.locator('.gw-pages-attention-list li')
    await rows.first().waitFor()
    assert.equal(await rows.count(), 2)
    for (const row of await rows.all()) {
      const link = row.locator('a')
      const appearance = () => link.locator('strong').evaluate(title => ({
        neutral: getComputedStyle(title).color === getComputedStyle(title.closest('li')).color,
        underline: getComputedStyle(title).textDecorationLine.includes('underline'),
      }))
      const plain = { neutral: true, underline: false }
      const active = { neutral: false, underline: true }
      assert.deepEqual(await appearance(), plain)
      await link.hover()
      assert.deepEqual(await appearance(), active)
      await row.locator('button').hover()
      assert.deepEqual(await appearance(), plain)
      await row.locator('button').focus()
      await page.keyboard.press('Shift+Tab')
      assert.deepEqual(await appearance(), active)
      await page.keyboard.press('Tab')
      assert.deepEqual(await appearance(), plain)
    }
  },
))

test('acknowledgement hides the exact episode in both views, with no acknowledgement list or duplicate cooldown', async () => {
  let current = [issue()]
  let providers = [sync]
  const report = () => ({ body: { items: [health({ cooldown_until: '2026-12-20T10:32:00Z', cooldown_reason: 'auth' })], alerts: current, provider_alerts: providers } })
  await open('#/dashboard', report, async ({ page, requests, settled }) => {
    const rows = page.locator('.gw-pages-attention-list li')
    await until(async () => assert.equal(await rows.count(), 2))
    const take = async (text, body) => {
      const req = await sentBy(requests, ack, () => btn(rows.filter({ hasText: text }), '已知晓').click())
      assert.deepEqual(req.body, body)
      await settled()
    }
    await take('upstream-alpha', { kind: 'route', id: 7, ack_token: issue().ack_token })
    assert.equal(await rows.count(), 1)
    await take('provider-one', { kind: 'provider', id: 31, ack_token: sync.ack_token })
    assert.equal(await page.locator('.gw-pages-attention').count(), 0)
    assert.doesNotMatch(await page.locator('main').innerText(), /已知晓|重新提醒/)
    await page.evaluate(() => { location.hash = '#/routes' })
    await page.locator('#route-21').waitFor()
    assert.equal(await page.locator('.gw-incident-list li').count(), 0)
    assert.match(await page.locator('#route-21').innerText(), /冷却/)
    current = [issue(9)]
    await page.clock.runFor(61_000)
    await page.locator('.gw-incident-list li').waitFor()
    assert.deepEqual((await sentBy(requests, ack, () => btn(page, '已知晓').click())).body, { kind: 'route', id: 9, ack_token: issue(9).ack_token })
    await settled()
    assert.equal(await page.locator('.gw-incident-list li').count(), 0)
    assert.equal(requests.filter(r => r.path === '/routes').length, 2)
  }, { timers: 'manual', routes: { [ack]: ({ body }) => {
    if (body.kind === 'provider') providers = []
    else current = []
    return { body: { ok: true } }
  } } })
})

test('failed acknowledgements are visible, fresh events replace old ones, controls never submit an edit', async () => {
  let current = issue()
  await open('#/routes', () => ({ body: { items: [], alerts: [current], provider_alerts: [] } }), async ({ page, requests, settled }) => {
    const row = page.locator('.gw-incident-list li')
    await sentBy(requests, ack, () => btn(row, '已知晓').click())
    await settled()
    assert.equal(await row.count(), 1)
    await page.locator('.ack-error').waitFor()
    current = issue(8)
    await page.clock.runFor(61_000)
    await settled()
    const retry = await sentBy(requests, ack, () => btn(row, '已知晓').click())
    assert.equal(retry.body.ack_token, current.ack_token)
    assert.equal(requests.filter(r => r.path === '/routes').length, 1)
  }, { timers: 'manual', routes: { [ack]: () => ({ status: 500, body: { error: 'save failed' } }) } })
})

test('help indicators use a regular pointer and the alert panel disappears on a foreground refresh', () => {
  let current = [issue()]
  return open('#/dashboard', () => ({ body: { items: [], alerts: current, provider_alerts: [] } }), async ({ page, settled, requests }) => {
    await page.locator('.gw-pages-attention').waitFor()
    assert.deepEqual(await page.locator('main .setting-help').evaluateAll(items => items.map(item => item.getAttribute('aria-label'))), [
      '了解今日请求', '了解今日费用', '了解需要关注',
    ])
    const hint = btn(page, '了解需要关注')
    assert.equal(await hint.evaluate(el => getComputedStyle(el).cursor), 'pointer')
    await hint.hover()
    assert.match(await page.getByRole('tooltip').innerText(), /停止本次线路告警的后续自动验证/)
    await page.keyboard.press('Escape')
    current = []
    await page.clock.runFor(61_000)
    await settled()
    assert.equal(await page.locator('.gw-pages-attention').count(), 0)
    assert.equal(requests.filter(r => r.path === '/dashboard').length, 1)
    assert.equal(requests.filter(r => r.path === '/route-health').length, 2)
  }, { timers: 'manual' })
})

test('a delayed health poll cannot bring back an acknowledged alert or hide a new one', async () => {
  const stale = Promise.withResolvers()
  let reads = 0
  await open('#/routes', () => {
    reads++
    if (reads === 2) return stale.promise
    return { body: { items: [], alerts: [issue(reads === 1 ? 7 : 9)], provider_alerts: [] } }
  }, async ({ page, requests, settled }) => {
    const row = page.locator('.gw-incident-list li')
    await row.waitFor()
    await settled()
    try {
      await sentBy(requests, 'GET /route-health', () => page.clock.runFor(61_000))
      await sentBy(requests, ack, () => btn(row, '已知晓').click())
      await row.waitFor({ state: 'detached' })
    } finally { stale.resolve({ body: { items: [], alerts: [issue()], provider_alerts: [] } }) }
    await settled()
    assert.equal(await row.count(), 0)
    await page.clock.runFor(61_000)
    await row.waitFor()
    const second = await sentBy(requests, ack, () => btn(row, '已知晓').click())
    assert.equal(second.body.id, 9)
  }, { timers: 'manual', routes: { [ack]: () => ({ body: { ok: true } }) } })
})

test('a stale provider acknowledgement reloads the alert and never dismisses the newer failure', async () => {
  let next = sync
  await open('#/dashboard', () => ({ body: { items: [], alerts: [], provider_alerts: next ? [next] : [] } }), async ({ page, requests, settled }) => {
    const confirm = () => sentBy(requests, ack, () => btn(page, '已知晓').click())
    await confirm()
    await settled()
    await page.locator('.ack-error').waitFor()
    assert.match(await page.locator('.gw-pages-attention').innerText(), /new failure/)
    assert.equal((await confirm()).body.ack_token, 'second')
    await settled()
    assert.equal(await page.locator('.ack-error, .gw-pages-attention').count(), 0)
  }, { routes: { [ack]: ({body}) => {
    if (body.ack_token === 'second') { next = null; return { body: { ok: true } } }
    next = { ...sync, last_sync_error: 'new failure', ack_token: 'second' }
    return { status: 409, body: { error: { code: 'health_alert_changed', message: 'stale' } } }
  } } })
})

test('an acknowledged sync failure stays hidden when a new dashboard cannot read health', async () => {
  let known = false
  await open('#/dashboard', () => known
    ? { status: 503, body: { error: 'health unavailable' } }
    : { body: { items: [], alerts: [], provider_alerts: [sync] } }, async ({ page, requests, settled }) => {
    await sentBy(requests, ack, () => btn(page, '已知晓').click())
    await settled()
    await page.reload()
    await page.locator('.attention-warning').waitFor()
    await settled()
    assert.equal(await page.locator('.gw-pages-attention').count(), 0)
    assert.doesNotMatch(await page.locator('main').innerText(), /old sync failure/)
  }, { routes: { [ack]: () => {
    known = true
    return { body: { ok: true } }
  } } })
})

test('an alert added by a health poll can locate a route created in another window', async () => {
  let created = false
  const newRoute = route({ id: 88, route_alias: 'another-window' })
  const report = () => ({ body: { items: [], alerts: created ? [alert({ route_id: 88 })] : [], provider_alerts: [] } })
  await open('#/routes', report, async ({ page, requests, settled }) => {
    const reads = () => requests.filter(row => row.path === '/routes').length
    await page.locator('#route-21').waitFor()
    await settled()
    created = true
    await page.clock.runFor(61_000)
    await settled()
    assert.equal(reads(), 1)
    await page.locator('.gw-incident-list a').click()
    await page.locator('#route-88.is-target').waitFor()
    assert.equal(reads(), 2)
    assert.equal(await page.locator('.target-missing').count(), 0)
  }, { timers: 'manual', routes: { 'GET /routes': () => list(route(), ...(created ? [newRoute] : []))() } })
})

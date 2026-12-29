import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import { after, before, test } from 'node:test'
import { labelled, launch, sentBy, until, withConsole } from './harness.mjs'
import { attempt, attemptReasoning, key, list, NOW, requestRow, runningRow } from './admin.fixture.mjs'
import { usageResponse } from './usage.fixture.mjs'

let browser
before(async () => { browser = await launch() })
after(() => browser?.close())

const settings = { revision: 's', timeouts: { request_body: 90, connect: 5, failover_after: 60, max_duration: 0, stream_idle: 240 }, retention: { metadata_days: 90 }, allow_private_upstreams: false }
const conflict = { status: 409, body: { error: { code: 'config_conflict', message: 'Configuration changed.' } } }
const fixtures = {
  'GET /dashboard': () => ({ body: {
    today_requests: 4, today_running: 4, running: 5, today_success_rate: null,
    recent: { items: [runningRow()] }, group_share: [], route_usage: [], days: [],
  } }),
  'GET /keys': list(key({ name: 'user-key' })), 'GET /keys/reasoning-models': list(), 'GET /model-groups': list(),
  'GET /route-health': () => ({ body: { items: [], alerts: [] } }), 'GET /routes': list(), 'GET /providers': list(),
  'GET /settings': () => ({ body: settings }),
  'GET /requests': () => ({ body: { items: [requestRow({ key_name: 'user-key' })], total: 1 } }),
  'GET /usage': ({ query }) => ({ body: usageResponse(query) }),
}
const open = (hash, body, { routes, ...options } = {}) => withConsole(browser, {
  hash, now: NOW, timezoneId: 'America/New_York', ...options, routes: { ...fixtures, ...routes },
}, body)
const button = (root, name) => root.getByRole('button', { name, exact: true })
const desktop = { width: 1440, height: 950 }
const mobile = { width: 390, height: 844 }

async function preferences(page, lang, zone) {
  await page.locator('.topbar .display-trigger').click()
  const modal = page.getByRole('dialog')
  if (lang) await modal.locator('[data-preference=language]').selectOption(lang)
  if (zone) await modal.locator('[data-preference=zone]').selectOption(zone)
  await modal.locator('.modal-footer button').click()
  await modal.waitFor({ state: 'detached' })
}

async function verifyLayout(page) {
  await page.evaluate(() => document.fonts.ready)
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), true)
}

async function verifyWordmark(page, selector) {
  const image = page.locator(selector).getByRole('img', { name: 'FeatherGate' })
  await image.waitFor({ state: 'attached' })
  await image.evaluate(img => img.decode())
  assert.match(await image.getAttribute('src'), /^data:image\/svg\+xml/)
  assert.ok(await image.evaluate(img => img.clientWidth > 0 && img.clientWidth <= img.parentElement.clientWidth))
}

test('language selection on sign-in keeps both fields and localizes a stable error code', () =>
  open('#/dashboard', async ({ page, requests, settled }) => {
    const password = page.locator('input[autocomplete=current-password]')
    const username = page.locator('input[autocomplete=username]')
    await verifyWordmark(page, '.login-intro')
    assert.equal(await page.title(), 'FeatherGate 管理控制台')
    await page.locator('.login-tools img').evaluate(img => img.decode())
    assert.deepEqual(await page.locator('link[rel=icon], link[rel=apple-touch-icon]').evaluateAll(links =>
      Promise.all(links.map(async link => {
        const icon = new Image()
        // Playwright suppresses requests ending in /favicon.ico, including explicit image loads.
        icon.src = link.href + '?decode'
        await icon.decode()
        return new URL(icon.src).pathname
      }))), ['/favicon.ico', '/favicon.svg', '/apple-touch-icon.png'])
    const recovery = page.locator('.login-footnote')
    await recovery.locator('summary').click()
    assert.deepEqual(await recovery.locator('code').allTextContents(), [
      'docker compose exec gateway /gateway admin reset-password', 'gateway admin reset-password',
    ])
    assert.match(await recovery.innerText(), /GATEWAY_DB/)
    await verifyLayout(page)
    await page.getByRole('button', { name: '了解管理员密码' }).click()
    assert.match(await page.getByRole('tooltip').innerText(), /随机密码/)
    await page.keyboard.press('Escape')
    await password.fill('not-a-secret')
    await username.fill('operator')
    await button(page, 'English').click()
    assert.equal(await page.title(), 'FeatherGate admin console')
    await page.getByRole('button', { name: 'About Admin password' }).click()
    assert.match(await page.getByRole('tooltip').innerText(), /random password/)
    await page.keyboard.press('Escape')
    assert.match(await recovery.innerText(), /GATEWAY_DB/)
    await verifyLayout(page)
    assert.equal(await page.locator('meta[name=description]').getAttribute('content'), await page.title())
    assert.equal(await username.inputValue(), 'operator')
    assert.equal(await password.inputValue(), 'not-a-secret')
    await sentBy(requests, 'POST /auth/login', () => button(page, 'Sign in').click())
    await settled()
    assert.equal(await page.getByRole('alert').innerText(), 'Invalid username or password.')
    await button(page, '简体中文').click()
    assert.equal(await page.getByRole('alert').innerText(), '用户名或密码错误。')
    await verifyLayout(page)
  }, { viewport: mobile, signedIn: false, routes: {
    'GET /auth/session': () => ({ status: 401 }),
    'POST /auth/login': () => ({ status: 401, body: { error: 'invalid username or password', code: 'invalid_credentials' } }),
  } }))

for (const viewport of [desktop, mobile]) {
  test('local preferences persist without changing Shanghai reporting windows at ' + viewport.width, () =>
    open('#/dashboard', async ({ page, requests, settled }) => {
      await page.locator('.metric-card').first().waitFor()
      await settled()
      await verifyWordmark(page, '.sidebar')
      const count = requests.length
      assert.equal(await page.locator('html').getAttribute('lang'), 'zh-CN')
      await preferences(page, 'en', 'UTC')
      await settled()
      assert.equal(requests.length, count)
      assert.equal(await page.locator('html').getAttribute('lang'), 'en')
      const card = await page.locator('.metric-card').first().innerText()
      assert.match(card, /4 running/)
      assert.match(card, /None finished/)
      assert.doesNotMatch(card, /0\.0%/)
      await verifyLayout(page)
      await page.reload()
      await page.getByRole('heading', { name: 'Gateway overview' }).waitFor()
      assert.equal(await page.locator('.sidebar__footer small').textContent(), 'UTC')
      assert.deepEqual(await page.evaluate(() => Object.keys(localStorage).sort()), ['gateway.console.language', 'gateway.console.timeZone'])
      await page.evaluate(() => { location.hash = '#/usage?range=today' })
      await page.locator('.gw-usage-kpi').first().waitFor()
      const reports = () => requests.filter(r => r.path === '/usage')
      assert.equal(reports()[0].query.from, '2026-12-19T16:00:00.000Z')
      const [download] = await Promise.all([page.waitForEvent('download'), button(page, 'Export CSV').click()])
      const csv = await readFile(await download.path(), 'utf8')
      assert.ok(csv.includes('Cost USD') && csv.includes('4.250000001'))
      assert.doesNotMatch(csv, /\p{Script=Han}/u)
      await preferences(page, 'zh-CN', 'local')
      await settled()
      assert.equal(reports().length, 1)
      assert.match(await page.locator('.gw-usage-range-text').innerText(), /America\/New_York/)
      await verifyLayout(page)
    }, { viewport }))

  test('request log effort and key policy fit after switching to English at ' + viewport.width, () =>
    open('#/requests', async ({ page }) => {
      const panel = page.locator('.gw-pages-requests')
      const effort = panel.locator('.reasoning-cell')
      await effort.waitFor()
      await preferences(page, 'en')
      await verifyLayout(page)
      assert.equal(await effort.locator('strong').textContent(), 'Unspecified → high')
      assert.equal(await effort.locator('.status-pill').textContent(), 'Key requires high')
      const headers = panel.locator('thead th').filter({ hasText: /^(Reasoning effort|Details)$/ })
      assert.deepEqual(await headers.allTextContents(), ['Reasoning effort', 'Details'])
      if (viewport === desktop) {
        assert.equal(await headers.first().isVisible(), true)
        assert.deepEqual(await headers.evaluateAll(items => items.filter(el => el.scrollWidth > el.clientWidth).map(el => el.textContent)), [])
      } else {
        await panel.locator('.gw-cards [data-label="Reasoning effort"]').waitFor()
      }
      for (const line of await effort.locator('strong, .table-subline').all()) {
        assert.ok(await line.evaluate(el => el.clientWidth > 0 && el.scrollWidth <= el.clientWidth), await line.textContent())
      }
    }, { viewport, routes: { 'GET /requests': list(requestRow({
      reasoning: { version: 1, received_effort: '', policy_mode: 'force', policy_scope: 'default', policy_effort: 'high', effective_effort: 'high' },
      attempts: [attempt({ reasoning: attemptReasoning() })],
    })) } }))
}

test('a linked instant and a manual draft survive zone changes without an extra query', () =>
  open('#/requests?from=2026-12-20T10:00:00.234Z&to=2026-12-20T10:30:00Z&end_exclusive=true', async ({ page, requests, settled }) => {
    const [from, to] = [0, 1].map(i => page.locator('.request-time input').nth(i))
    await until(async () => assert.equal(await from.inputValue(), '2026-12-20T18:00:00.234'))
    const reads = () => requests.filter(r => r.path === '/requests')
    await to.fill('2026-12-20T19:10')
    await preferences(page, 'en', 'America/New_York')
    assert.equal(await from.inputValue(), '2026-12-20T05:00:00.234')
    assert.equal(await to.inputValue(), '2026-12-20T06:10')
    assert.equal(reads().length, 1)
    await button(page, 'Apply filters').click()
    await settled()
    assert.equal(reads().at(-1).query.to, '2026-12-20T11:10:00.000Z')
    assert.equal(reads().at(-1).query.from, '2026-12-20T10:00:00.234Z')
    await verifyLayout(page)
    await from.fill('2026-11-01T01:30')
    await button(page, 'Apply filters').click()
    assert.match(await page.getByRole('alert').innerText(), /occurs twice/)
    await preferences(page, 'en', 'UTC')
    await button(page, 'Apply filters').click()
    assert.match(await page.getByRole('alert').innerText(), /Re-enter/)
    assert.equal(reads().length, 2)
    await from.fill('2026-11-01T05:30')
    await button(page, 'Apply filters').click()
    await settled()
    assert.equal(reads().at(-1).query.from, '2026-11-01T05:30:00.000Z')
  }, { viewport: mobile }))

test('settings drafts, errors and account fields survive an in-place language change', () =>
  open('#/settings', async ({ page, requests, settled }) => {
    const content = page.locator('.settings-content')
    const connect = content.getByLabel('连接超时', { exact: true })
    await connect.fill('37')
    await sentBy(requests, 'PATCH /settings', () => button(page, '保存网关设置').click())
    await settled()
    await preferences(page, 'en')
    assert.equal(await content.getByLabel('Connect timeout', { exact: true }).inputValue(), '37')
    assert.match(await content.getByRole('alert').innerText(), /changed elsewhere/)
    const nav = page.getByRole('navigation', { name: 'Settings sections' })
    for (const section of ['Log retention', 'Import / export', 'System status', 'Display preferences', 'Account']) {
      await button(nav, section).click()
      if (section === 'Log retention' || section === 'Account') await content.locator('.settings-guide summary').click()
      await verifyLayout(page)
      const text = await content.innerText()
      if (section === 'Log retention') assert.match(text, /docker compose logs gateway/)
      if (section === 'Display preferences') assert.equal(await content.locator('option[lang="zh-CN"]').textContent(), '简体中文')
      assert.doesNotMatch(text.replace('简体中文', ''), /\p{Script=Han}/u)
    }
    assert.match(await content.innerText(), /Run these commands on server/)
    assert.deepEqual(await content.locator('.read-only-box code').allTextContents(), [
      'docker compose exec gateway /gateway admin reset-password', 'gateway admin reset-password',
      'gateway admin credentials-path', 'gateway admin apply-credentials',
    ])
    const password = content.locator('[autocomplete=current-password]')
    await password.fill('local-fixture')
    await preferences(page, 'zh-CN')
    assert.equal(await password.inputValue(), 'local-fixture')
    assert.equal(requests.filter(r => r.method !== 'GET').length, 1)
  }, { viewport: mobile, routes: { 'PATCH /settings': () => conflict } }))

test('a rejected Key rotation stays translated without repeating the write', () =>
  open('#/keys', async ({ page, requests, settled }) => {
    page.once('dialog', dialog => dialog.accept())
    await sentBy(requests, 'POST /keys/11/rotate', () => button(page, '轮换').click())
    await settled()
    const message = page.locator('.page-error .form-error')
    assert.match(await message.textContent(), /重新读取/)
    await preferences(page, 'en')
    assert.match(await message.textContent(), /user-key.*rotation failed.*confirming/)
    assert.equal(requests.filter(r => r.method !== 'GET').length, 1)
    assert.equal(await page.locator('.secret-once').count(), 0)
  }, { routes: { 'POST /keys/11/rotate': () => conflict } }))

test('history navigation closes preferences before restoring the probe save dialog', () =>
  open('#/requests', async ({ page, requests, settled }) => {
    await page.locator('.gw-req-row').first().waitFor()
    await page.evaluate(() => { location.hash = '#/probe' })
    const field = name => labelled(page.locator('.tool-form-panel'), name)
    await field('Base URL').fill('https://fixture.invalid/v1')
    await field('API Key').fill('synthetic')
    await sentBy(requests, 'POST /tools/probe', () => button(page, '开始探测').click())
    await button(page, '保存为 Provider').click()
    await labelled(page.getByRole('dialog'), '备注').fill('draft')
    await page.goBack()
    await page.locator('.gw-req-row').first().waitFor()
    await page.locator('.topbar .display-trigger').click()
    await page.getByRole('dialog', { name: '语言和时区' }).waitFor()
    await page.goForward()
    await button(page, '保存 Provider').waitFor()
    await settled()
    assert.equal(await page.getByRole('dialog').count(), 1)
    assert.equal(await page.locator('select[data-preference=language]').count(), 0)
    assert.equal(await page.evaluate(() => !!document.activeElement.closest('[role=dialog]')), true)
    assert.equal(await labelled(page.getByRole('dialog'), '备注').inputValue(), 'draft')
    assert.equal(requests.some(r => r.path === '/providers' && r.method === 'POST'), false)
  }, { routes: {
    'POST /tools/probe': () => ({ body: { credentials_persisted: false, detected_protocol: 'openai', attempts: [
      { protocol: 'openai', success: true, http_status: 200, models: ['demo'], duration_ms: 50 },
    ] } }),
  } }))

test('stored read errors keep translated instructions on a language change', () =>
  open('#/settings', async ({ page, requests, settled }) => {
    await page.getByText(/网关返回的设置不完整/).waitFor()
    await preferences(page, 'en')
    assert.match(await page.getByRole('alert').innerText(), /incomplete settings/)
    await page.evaluate(() => { location.hash = '#/keys' })
    await page.getByText('Request failed (502)', { exact: true }).waitFor()
    await preferences(page, 'zh-CN')
    await settled()
    assert.equal(await page.getByRole('alert').innerText(), '请求失败 (502)')
    assert.equal(requests.filter(r => r.path === '/keys').length, 1)
  }, { routes: { 'GET /settings': () => ({ body: {} }), 'GET /keys': () => ({ status: 502 }) } }))

test('an IANA name can be entered even when it is missing from the suggestions', () =>
  open('#/settings', async ({ page }) => {
    await page.locator('.topbar .display-trigger').click()
    const form = page.getByRole('dialog')
    await button(form, '了解显示时区').click()
    assert.match(await page.getByRole('tooltip').innerText(), /Asia\/Shanghai/)
    await page.keyboard.press('Escape')
    assert.equal(await form.isVisible(), true)
    await form.locator('summary').click()
    await form.getByLabel('IANA 时区名称').fill('not/a-zone')
    await button(form, '应用时区').click()
    assert.equal(await form.getByRole('alert').count(), 1)
    assert.equal(await form.locator('[data-preference=zone]').inputValue(), 'gateway')
    await form.getByLabel('IANA 时区名称').fill('Asia/Kathmandu')
    await button(form, '应用时区').click()
    assert.match(await form.locator('.read-only-box').innerText(), /16:15:00/)
    await button(form, '完成').click()
    assert.equal(await page.locator('.sidebar__footer small').textContent(), 'Asia/Kathmandu')
  }))

test('a customized build uses the selected server label in both languages', async () => {
  const { tmpdir } = await import('node:os')
  const { join } = await import('node:path')
  const { mkdtempDisposableSync } = await import('node:fs')
  const { renderConsole, emitConsole } = await import('../build-console.mjs')
  const scratch = mkdtempDisposableSync(join(tmpdir(), 'gateway-i18n-'))
  const original = process.env.CONSOLE_DIST
  try {
    const dir = join(scratch.path, 'dist')
    emitConsole(dir, await renderConsole({ machine: 'box1', api: 'api.custom.invalid' }))
    process.env.CONSOLE_DIST = dir
    const custom = await import('./harness.mjs?custom-presets')
    await custom.withConsole(browser, { hash: '#/settings', now: NOW, routes: fixtures }, async ({ page }) => {
      await button(page, '账号设置').click()
      const commands = page.locator('.settings-content')
      await commands.locator('.settings-guide summary').click()
      assert.match(await commands.innerText(), /在 box1 本机执行/)
      await preferences(page, 'en')
      assert.match(await commands.innerText(), /Run these commands on box1/)
    })
  } finally {
    if (original === undefined) delete process.env.CONSOLE_DIST
    else process.env.CONSOLE_DIST = original
    scratch.remove()
  }
})

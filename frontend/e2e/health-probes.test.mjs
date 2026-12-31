import assert from 'node:assert/strict'
import { test } from 'node:test'
import { alert, list, NOW, route } from './admin.fixture.mjs'
import { sentBy } from './harness.mjs'
import { conflict, failure, gate, SETTINGS, withWriteConsole } from './writes/fixture.mjs'

const policy = { catalog_enabled: true, text_enabled: false, daily_limit: 30, incident_limit: 8 }
const usage = { day: '2026-12-20', attempts: 7, catalog: 3, text: 4, tokens: 1250, cost_nano: 2500000, unknown_cost: 2 }
const usagePath = '/route-health/probes'
const button = (scope, name) => scope.getByRole('button', { name, exact: true })
const { retention, ...gateway } = SETTINGS

async function english(page) {
  await page.locator('.topbar .display-trigger').click()
  const dialog = page.getByRole('dialog')
  await dialog.locator('[data-preference=language]').selectOption('en')
  await button(dialog, 'Done').click()
  await dialog.waitFor({ state: 'detached' })
}

function settings(routes, check, width = 1440) {
  return withWriteConsole({
    hash: '#/settings', now: NOW, timers: 'manual', viewport: { width, height: 880 },
    routes: {
      'GET /settings': () => ({ body: { ...SETTINGS, health_probes: policy } }),
      'GET /route-health/probes': () => ({ body: usage }),
      ...routes,
    },
  }, async ({ page, requests, settled }) => {
    const content = page.locator('.settings-content')
    const panel = content.locator('[data-health-probes]')
    await content.getByLabel('连接超时', { exact: true }).waitFor()
    await settled()
    await check({
      page, requests, settled, content, panel, summary: panel.locator('[data-probe-summary]'),
      catalog: panel.getByRole('checkbox', { name: '自动验证模型目录', exact: true }),
      text: panel.getByRole('checkbox', { name: '自动验证纯文本调用', exact: true }),
      daily: panel.getByRole('spinbutton', { name: '全网关每日上限', exact: true }),
      incident: panel.getByRole('spinbutton', { name: '单次故障累计上限', exact: true }),
      section: name => button(page.locator('.settings-nav'), name).click(),
      save: () => sentBy(requests, 'PATCH /settings', () => button(content, '保存网关设置').click()),
      refresh: () => sentBy(requests, 'GET ' + usagePath, () => button(panel, '刷新验证用量').click()),
      reads: () => requests.filter(r => r.path === usagePath).length,
    })
  })
}

test('text checks require opt-in and the gateway submits the complete policy with its revision', () => settings({
  'PATCH /settings': ({ body }) => ({ body: { ...SETTINGS, ...body, revision: 's-2' } }),
}, async ({ page, panel, catalog, text, daily, incident, save, content, requests }) => {
  assert.equal(await catalog.isChecked(), true)
  assert.equal(await text.isChecked(), false)
  assert.deepEqual([await daily.inputValue(), await incident.inputValue()], ['30', '8'])
  const warning = panel.locator('#probe-cost-warning')
  assert.equal(await warning.isVisible(), true)
  assert.match(await warning.innerText(), /费用.*Token.*不生成图片或音频/s)
  assert.match(await text.getAttribute('aria-describedby'), /probe-cost-warning/)
  assert.equal(await daily.getAttribute('aria-describedby'), 'probe-daily-limit-help')
  assert.equal(await incident.getAttribute('aria-describedby'), 'probe-incident-limit-help')
  assert.match(await page.locator('#probe-daily-limit-help').textContent(), /共用限额.*00:00（上海）/)
  await button(panel, '了解单次故障累计上限').click()
  assert.match(await page.getByRole('tooltip').innerText(), /共用限额.*跨天或重启/)
  await page.keyboard.press('Escape')
  await catalog.uncheck()
  await text.check()
  assert.equal(await warning.isVisible(), true)
  await daily.fill('1000')
  await incident.fill('1')
  assert.equal(requests.some(r => r.method !== 'GET'), false)
  assert.deepEqual((await save()).body, {
    ...gateway, health_probes: { catalog_enabled: false, text_enabled: true, daily_limit: 1000, incident_limit: 1 },
  })
  await content.locator('.success-banner').waitFor()
}))

test('a delayed save locks only check controls and separates paid drafts from confirmed state', () => {
  const pending = gate()
  let attempts = 0
  return settings({
    'PATCH /settings': async ({ body }) => {
      if (++attempts > 1) return failure
      await pending.passed
      return { body: { ...SETTINGS, ...body, revision: 's-2' } }
    },
  }, async ({ panel, text, daily, content, save, settled, section }) => {
    const notice = panel.locator('[data-probe-notice]')
    const controls = panel.locator('input')
    const locked = async expected => assert.deepEqual(await controls.evaluateAll(fields => fields.map(f => f.disabled)), Array(4).fill(expected))
    await text.check()
    assert.match(await notice.innerText(), /仍关闭/)
    try {
      assert.equal((await save()).body.health_probes.text_enabled, true)
      await locked(true)
      assert.match(await notice.innerText(), /正在保存/)
      assert.equal(await content.getByLabel('连接超时', { exact: true }).isEnabled(), true)
      await section('日志保留')
      await section('网关设置')
      await locked(true)
    } finally { pending.open() }
    await settled()
    await locked(false)
    assert.equal(await text.isChecked(), true)
    assert.equal(await notice.count(), 0)
    await text.uncheck()
    assert.match(await notice.innerText(), /仍开启.*费用/)
    await daily.fill('43')
    const second = await save()
    assert.equal(second.body.revision, 's-2')
    assert.equal(second.body.health_probes.text_enabled, false)
    await settled()
    assert.match(await notice.innerText(), /待核实/)
    assert.doesNotMatch(await notice.innerText(), /仍开启|仍关闭/)
    assert.equal(await text.isChecked(), false)
    assert.equal(await daily.inputValue(), '43')
    await locked(false)
  })
})

test('both check limits reject blank, fractional and out-of-range input before any PATCH', () => settings({}, async ({
  content, requests, settled, daily, incident,
}) => {
  for (const [field, max] of [[daily, 1000], [incident, 32]]) {
    for (const value of ['', '0', '1.5', String(max + 1)]) {
      await field.fill(value)
      assert.equal(await field.evaluate(el => el.checkValidity()), false, value)
      await button(content, '保存网关设置').click()
    }
    for (const value of ['1', String(max)]) {
      await field.fill(value)
      assert.equal(await field.evaluate(el => el.checkValidity()), true, value)
    }
  }
  await settled()
  assert.equal(requests.some(r => r.method === 'PATCH'), false)
}))

test('legacy settings neither show nor submit check controls and never request usage', () => settings({
  'GET /settings': () => ({ body: SETTINGS }),
  'PATCH /settings': () => ({ body: { ...SETTINGS, revision: 's-2' } }),
}, async ({ panel, save, page, reads, settled }) => {
  assert.equal(await panel.count(), 0)
  assert.deepEqual((await save()).body, gateway)
  await page.clock.runFor(61_000)
  await settled()
  assert.equal(reads(), 0)
}))

test('an incomplete policy prevents saving or reading usage until a valid retry', () => {
  let current = { ...policy, text_enabled: null }
  return withWriteConsole({
    hash: '#/settings', now: NOW, routes: {
      'GET /settings': () => ({ body: { ...SETTINGS, health_probes: current } }),
      'GET /route-health/probes': () => ({ body: usage }),
    },
  }, async ({ page, requests, settled }) => {
    const content = page.locator('.settings-content')
    assert.match(await content.getByRole('alert').innerText(), /设置不完整/)
    assert.equal(await button(content, '保存网关设置').count(), 0)
    assert.equal(requests.some(r => r.path === usagePath), false)
    current = policy
    await sentBy(requests, 'GET /settings', () => button(content, '重试').click())
    await settled()
    assert.equal(await content.getByRole('checkbox', { name: '自动验证纯文本调用', exact: true }).isChecked(), false)
    assert.equal(requests.filter(r => r.path === usagePath).length, 1)
  })
})

test('retention omits the pending text opt-in and conflicts preserve its draft', () => settings({
  'PATCH /settings': ({ body }) => body.retention
    ? { body: { ...SETTINGS, ...body, health_probes: policy, revision: 's-2' } } : conflict,
}, async ({ text, daily, section, content, requests, save, settled }) => {
  await text.check()
  await daily.fill('42')
  await section('日志保留')
  const saved = await sentBy(requests, 'PATCH /settings', () => button(content, '保存保留策略').click())
  assert.deepEqual(saved.body, { revision: SETTINGS.revision, retention })
  await settled()
  await section('网关设置')
  assert.deepEqual((await save()).body, { ...gateway, revision: 's-2', health_probes: { ...policy, text_enabled: true, daily_limit: 42 } })
  await settled()
  assert.match(await content.getByRole('alert').innerText(), /已被其他操作修改/)
  assert.match(await content.locator('[data-probe-notice]').innerText(), /待核实/)
  assert.equal(await text.isChecked(), true)
  assert.equal(await daily.inputValue(), '42')
}))

test('usage is read on demand, preserves the draft and distinguishes missing costs in both languages on mobile', () => {
  let answer = { body: usage }
  return settings({ 'GET /route-health/probes': () => answer }, async ({
    page, panel, summary, daily, reads, refresh, settled,
  }) => {
    assert.deepEqual(await summary.locator('dd').allTextContents(), ['7', '3', '4', '1,250', '$0.0025'])
    assert.match(await summary.innerText(), /2026-12-20 · 上海/)
    assert.match(await summary.innerText(), /2 次文本验证费用未知/)
    await daily.fill('64')
    await page.clock.runFor(125_000)
    await settled()
    assert.equal(reads(), 1)
    for (const response of [failure, { body: { ...usage, tokens: null } }]) {
      answer = response
      await refresh()
      await settled()
      assert.match(await summary.innerText(), /刷新失败/)
      assert.match(await summary.innerText(), /1,250/)
    }
    answer = { body: { ...usage, tokens: 1600 } }
    await refresh()
    await settled()
    assert.doesNotMatch(await summary.innerText(), /刷新失败/)
    assert.equal(await daily.inputValue(), '64')
    const fits = () => page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)
    assert.equal(await fits(), true)
    await english(page)
    assert.match(await panel.locator('#probe-cost-warning').innerText(), /charges.*no images or audio/s)
    assert.match(await summary.innerText(), /Reported tokens\s+1,600/)
    assert.match(await summary.innerText(), /Known cost\s+\$0\.0025/)
    assert.match(await summary.innerText(), /2 text checks is unknown/)
    assert.equal(await panel.getByLabel('Daily gateway limit', { exact: true }).inputValue(), '64')
    assert.equal(await fits(), true)
    assert.equal(reads(), 4)
  }, 390)
})

test('Tokyo shows the gateway quota window, reset and cleanup in local time without changing settings', () =>
  settings({}, async ({ page, summary, content, reads, section, requests }) => {
    await page.locator('.topbar .display-trigger').click()
    const dialog = page.getByRole('dialog')
    await dialog.locator('[data-preference=zone]').selectOption('Asia/Tokyo')
    await button(dialog, '完成').click()
    await dialog.waitFor({ state: 'detached' })
    assert.equal(await summary.locator('header span').innerText(), '2026-12-20 01:00 – 12-21 01:00 · 东京')
    const reset = page.locator('#probe-daily-limit-help')
    assert.match(await reset.textContent(), /下次重置.*01:00（东京）/)
    await english(page)
    assert.match(await reset.textContent(), /next reset.*01:00 \(Tokyo\)/)
    assert.match(await summary.innerText(), /01:00 – 12-21 01:00 · Tokyo/)
    assert.equal(reads(), 1)
    await section('Log retention')
    await content.getByText('Next at 05:10 (Tokyo)', { exact: true }).waitFor()
    assert.doesNotMatch(await content.innerText(), /上海|Shanghai/)
    assert.equal(requests.some(r => r.method !== 'GET'), false)
  }, 390))

test('system status advances an expired sync date but keeps an absent schedule unknown', async () => {
  for (const [next, expected] of [['2026-07-20T20:00:00Z', '12/21 04:00'], [undefined, '—']]) {
    await settings({ 'GET /system/status': () => ({ body: { next_automatic_sync_at: next } }) }, async ({ section, content }) => {
      await section('系统状态')
      const row = content.locator('.detail-grid > div').filter({ hasText: '下次模型同步' })
      assert.equal(await row.locator('dd').innerText(), expected)
    })
  }
})

test('leaving the gateway cancels pending usage and the next visit reads fresh counts', () => {
  const pending = gate()
  let calls = 0
  return settings({
    'GET /route-health/probes': async () => {
      const id = ++calls
      if (id === 2) await pending.passed
      return { body: { ...usage, tokens: 100 + id } }
    },
  }, async ({ page, section, refresh, summary, settled }) => {
    try {
      await refresh()
      assert.equal(await button(summary, '刷新验证用量').isDisabled(), true)
      const cancelled = page.waitForEvent('requestfailed', request => request.url().endsWith(usagePath))
      await section('日志保留')
      assert.match((await cancelled).failure().errorText, /ABORTED/)
      await section('网关设置')
      await summary.getByText('103', { exact: true }).waitFor()
    } finally { pending.open() }
    await settled()
    assert.equal(calls, 3)
    assert.doesNotMatch(await summary.innerText(), /102/)
  })
})

test('check details, distinct recovery conditions and updated limits stay on Routes', () => {
  const last_at = '2026-12-20T10:22:00Z'
  const next_at = '2026-12-20T10:42:00Z'
  const catalog = alert({ kind: 'catalog_missing', ack_token: 'route:1', probe: {
    kind: 'catalog', attempts: 2, limit: 8, phase: 'scheduled', status: 'missing', last_at, next_at, next_kind: 'catalog',
  } })
  let text = { kind: 'catalog', attempts: 1, limit: 8, phase: 'scheduled', status: 'ok', http_status: 200, last_at, next_at, next_kind: 'stream' }
  return withWriteConsole({
    hash: '#/dashboard', now: NOW, timers: 'manual', routes: {
      'GET /dashboard': () => ({ body: { today_requests: 0, days: [], recent: { items: [] }, group_share: [], route_usage: [] } }),
      'GET /routes': list(route(), route({ id: 22, route_alias: 'route-beta', upstream_model: 'beta' })),
      'GET /providers': list(),
      'GET /route-health': () => ({ body: { items: [], provider_alerts: [], alerts: [
        catalog, alert({ id: 2, route_id: 22, ack_token: 'route:2', upstream_model: 'beta', probe: text }),
      ] } }),
    },
  }, async ({ page, requests, settled }) => {
    const attention = page.locator('.gw-pages-attention-list')
    await attention.waitFor()
    await settled()
    assert.equal(await attention.locator('li').count(), 2)
    assert.doesNotMatch(await attention.innerText(), /验证|18:42/)
    await attention.locator('a[href="#/routes?id=22"]').click()
    const status = id => page.locator('.gw-incident-list a[href="#/routes?id=' + id + '"] .probe-status')
    assert.match(await status(21).innerText(), /本次故障累计验证 2 \/ 8.*本次目录未查到.*目录可见不代表生成已恢复/s)
    assert.match(await status(22).innerText(), /本次故障累计验证 1 \/ 8.*上次 目录验证.*18:22.*HTTP 200.*下次 流式文本验证.*18:42.*可能收费.*连续 2 次/s)
    text = { kind: 'catalog', attempts: 1, limit: 8, phase: 'waiting', status: 'ok', last_at }
    await sentBy(requests, 'GET /route-health', () => button(page, '刷新路由状态').click())
    await settled()
    assert.match(await status(22).innerText(), /暂无自动验证计划/)
    assert.doesNotMatch(await status(22).innerText(), /下次|等待验证/)
    await english(page)
    assert.match(await status(21).innerText(), /Catalog.*Model not found in this catalog response.*catalog listing/s)
    text = { kind: 'stream', attempts: 2, limit: 8, phase: 'confirming', status: 'ok', last_at, next_at, next_kind: 'stream' }
    await sentBy(requests, 'GET /route-health', () => button(page, 'Refresh route health').click())
    await settled()
    assert.match(await status(22).innerText(), /Waiting for confirmation.*Last check Streaming text.*Next check Streaming text.*two consecutive successful text checks/s)
    text = { kind: 'text', attempts: 8, limit: 8, phase: 'exhausted', status: 'timeout', last_at }
    await sentBy(requests, 'GET /route-health', () => button(page, 'Refresh route health').click())
    await settled()
    assert.match(await status(22).innerText(), /Checks for this incident 8 \/ 8.*Incident limit reached.*Last check Text.*Timed out/s)
    assert.doesNotMatch(await status(22).innerText(), /Next check/)
    assert.equal(requests.filter(r => r.path === usagePath).length, 0)
  })
})

test('a bare 409 never confirms a paid text draft', () => settings({
  'PATCH /settings': () => ({ status: 409, body: { error: 'settings changed' } }),
}, async ({ content, text, save, settled }) => {
  await text.check()
  await save()
  await settled()
  assert.match(await content.getByRole('alert').innerText(), /已被其他操作修改/)
  assert.match(await content.locator('[data-probe-notice]').innerText(), /待核实/)
  assert.equal(await text.isChecked(), true)
  assert.equal(await content.locator('.success-banner').count(), 0)
}))

test('a long English check fits beside its acknowledgement on a narrow screen and clears on both pages', () => {
  const problem = alert({ id: 9, ack_token: 'route:9', upstream_model: 'long-name-'.repeat(10), probe: {
    kind: 'catalog', attempts: 1, limit: 8, phase: 'scheduled', status: 'ok', http_status: 200,
    last_at: '2026-12-20T10:22:00Z', next_at: '2026-12-20T10:42:00Z', next_kind: 'stream',
  } })
  let alerts = [problem]
  const acknowledge = 'POST /route-health/acknowledge'
  return withWriteConsole({
    hash: '#/routes', viewport: { width: 320, height: 820 }, now: NOW, routes: {
      'GET /dashboard': () => ({ body: { today_requests: 0, days: [], recent: { items: [] }, group_share: [], route_usage: [] } }),
      'GET /routes': list(route()),
      'GET /providers': list(),
      'GET /route-health': () => ({ body: { items: [], provider_alerts: [], alerts } }),
      [acknowledge]: () => { alerts = []; return { body: { ok: true } } },
    },
  }, async ({ page, requests, settled }) => {
    const issue = page.locator('.gw-incident-list li')
    await issue.waitFor()
    await english(page)
    assert.match(await issue.innerText(), /May incur charges/)
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth))
    const dismiss = button(issue, 'Acknowledge')
    const linkBox = await issue.locator('a').boundingBox()
    const buttonBox = await dismiss.boundingBox()
    assert.ok(linkBox.x + linkBox.width <= buttonBox.x && buttonBox.x + buttonBox.width <= 320)
    const sent = await sentBy(requests, acknowledge, () => dismiss.click())
    assert.deepEqual(sent.body, { kind: 'route', id: 9, ack_token: 'route:9' })
    await issue.waitFor({ state: 'detached' })
    await sentBy(requests, 'GET /route-health', () => page.evaluate(() => { location.hash = '#/dashboard' }))
    await settled()
    assert.equal(await page.locator('.gw-pages-attention').count(), 0)
  })
})

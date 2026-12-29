import assert from 'node:assert/strict'
import { test } from 'node:test'
import { NOW } from './admin.fixture.mjs'
import { sentBy, until } from './harness.mjs'
import { conflict, failure, gate, SETTINGS, withWriteConsole } from './writes/fixture.mjs'

const MiB = 1024 * 1024
const snapshot = (values = {}) => ({
  memory_limit_mib: 0, limit_bytes: 384 * MiB, source: 'host', clamped: false,
  go_limit_bytes: 307 * MiB, host_bytes: 960 * MiB, rss_bytes: 61 * MiB,
  working_bytes: 48 * MiB, held_bytes: 5 * MiB, reserved_bytes: 6 * MiB, committed_bytes: 11 * MiB,
  response_bytes: 2 * MiB, peak_response_bytes: 3 * MiB, peak_bytes: 17 * MiB, queue_bytes: 0,
  pressure_percent: 14, state: 'normal', active: 2, uploading: 1, decoding: 0, executing: 1, probing: 0,
  canceling: 0, waiting: 0, peak_active: 4, peak_waiting: 2, admitted: 10, rejected: 1, too_large: 0,
  timed_out: 0, canceled: 0, waited: 2, wait_us: 2000, max_wait_us: 1500, ...values,
})
const settings = (limit = 0, revision = 's-1') => ({
  ...SETTINGS, revision, memory_limit_mib: limit,
  memory: limit ? snapshot({ source: 'manual', memory_limit_mib: limit, limit_bytes: limit * MiB }) : snapshot(),
})
const button = (scope, name) => scope.getByRole('button', { name, exact: true })

function open(routes, check, width = 1440) {
  return withWriteConsole({
    hash: '#/settings', now: NOW, timers: 'manual', viewport: { width, height: 880 },
    routes: {
      'GET /settings': () => ({ body: settings() }),
      'GET /system/memory': () => ({ body: snapshot() }),
      ...routes,
    },
  }, async ({ page, requests, settled }) => {
    const content = page.locator('.settings-content')
    await content.getByLabel('连接超时', { exact: true }).waitFor()
    await settled()
    await check({
      page, content, requests, settled,
      input: content.locator('#memory-limit-mib'),
      summary: content.locator('[data-memory-summary]'),
      pressure: content.locator('[data-memory-pressure]'),
      effective: content.locator('[data-memory-effective]'),
      source: content.locator('[data-memory-source]'),
      refresh: content.locator('[data-memory-refresh]'),
      section: name => button(page.locator('.settings-nav'), name).click(),
      save: () => sentBy(requests, 'PATCH /settings', () => button(content, '保存网关设置').click()),
      polls: () => requests.filter(r => r.path === '/system/memory').length,
      advance: async ms => { await page.clock.runFor(ms); await settled() },
    })
  })
}

test('a legacy gateway never receives a memory setting or a memory poll', () => open({
  'GET /settings': () => ({ body: SETTINGS }),
  'PATCH /settings': () => ({ body: { ...SETTINGS, revision: 's-2' } }),
}, async ({ content, input, summary, save, section, polls, advance }) => {
  assert.equal(await input.count(), 0)
  assert.equal(await content.locator('[data-memory-settings]').count(), 0)
  await advance(11_000)
  const { retention, ...legacy } = SETTINGS
  assert.deepEqual((await save()).body, legacy)
  await content.locator('.success-banner').waitFor()
  await section('系统状态')
  await advance(11_000)
  assert.equal(await summary.count(), 0)
  assert.equal(polls(), 0)
}))

test('memory limit saves only the gateway fields and blank restores automatic sizing', () => {
  let current = settings()
  return open({
    'GET /settings': () => ({ body: current }),
    'GET /system/memory': () => ({ body: current.memory }),
    'PATCH /settings': ({ body }) => {
      current = settings(body.memory_limit_mib, body.revision === 's-1' ? 's-2' : 's-3')
      return { body: current }
    },
  }, async ({ content, input, save, settled, source, effective }) => {
    assert.equal(await content.locator('[data-memory-settings]').count(), 1)
    assert.equal(await input.inputValue(), '')
    assert.match(await source.innerText(), /主机内存/)
    assert.match(await effective.innerText(), /384/)
    const { retention, ...gateway } = SETTINGS
    await input.fill('512')
    assert.deepEqual((await save()).body, { ...gateway, memory_limit_mib: 512 })
    await settled()
    assert.equal(await input.inputValue(), '512')
    assert.match(await source.innerText(), /手动设置/)
    assert.match(await effective.innerText(), /512/)
    await input.fill('')
    assert.deepEqual((await save()).body, { ...gateway, revision: 's-2', memory_limit_mib: 0 })
    await settled()
    assert.equal(await input.inputValue(), '')
    assert.match(await source.innerText(), /主机内存/)
  })
})

test('the limit accepts both boundaries and blocks invalid submits locally', () => open({}, async ({ input, content, requests, settled }) => {
  assert.equal(await input.getAttribute('inputmode'), 'numeric')
  for (const value of ['', '32', '1048576']) {
    await input.fill(value)
    assert.equal(await input.evaluate(field => field.checkValidity()), true, value)
  }
  for (const value of ['0', '31', '32.5', '1048577', ' 32', '1e3', '32MiB']) {
    await input.fill(value)
    assert.equal(await input.evaluate(field => field.checkValidity()), false, value)
    await button(content, '保存网关设置').click()
    await settled()
  }
  assert.equal(requests.filter(r => r.method === 'PATCH').length, 0)
}))

test('retention omits the memory draft and a conflicting gateway save preserves it until reload', () => {
  let current = settings(256)
  return open({
    'GET /settings': () => ({ body: current }),
    'GET /system/memory': () => ({ body: current.memory }),
    'PATCH /settings': ({ body }) => {
      if (!body.retention) return conflict
      current = { ...current, revision: 's-2', retention: body.retention }
      return { body: current }
    },
  }, async ({ content, input, section, save, requests, settled }) => {
    await input.fill('512')
    await section('日志保留')
    await content.getByLabel('日志保留天数', { exact: true }).fill('29')
    const retention = await sentBy(requests, 'PATCH /settings', () => button(content, '保存保留策略').click())
    assert.deepEqual(retention.body, { revision: 's-1', retention: { metadata_days: 29 } })
    await settled()
    await section('网关设置')
    assert.equal(await input.inputValue(), '512')
    current = settings(768, 'external-change')
    const { body } = await save()
    assert.deepEqual([body.revision, body.memory_limit_mib], ['s-2', 512])
    await settled()
    assert.match(await content.getByRole('alert').innerText(), /已被其他操作修改，没有保存/)
    assert.equal(await input.inputValue(), '512')
    await sentBy(requests, 'GET /settings', () => button(content, '放弃未保存的改动并重新读取').click())
    await settled()
    assert.equal(await input.inputValue(), '768')
  })
})

test('a missing memory reading does not lock editing, but an incomplete save cannot claim success', () => open({
  'GET /settings': () => ({ body: { ...settings(128), memory: null } }),
  'GET /system/memory': () => failure,
  'PATCH /settings': () => ({ body: { ...SETTINGS, revision: 's-2' } }),
}, async ({ input, content, refresh, polls, save, settled }) => {
  assert.equal(polls(), 1)
  assert.equal(await refresh.isVisible(), true)
  assert.equal(await input.inputValue(), '128')
  await input.fill('256')
  assert.equal((await save()).body.memory_limit_mib, 256)
  await settled()
  assert.match(await content.getByRole('alert').innerText(), /无法确认设置是否已保存/)
  assert.equal(await content.locator('.success-banner').count(), 0)
  assert.equal(await input.inputValue(), '256')
}))

test('a delayed memory read cannot replace the saved value, live source or new revision', () => {
  const stale = gate()
  const saving = gate()
  return open({
    'GET /system/memory': async () => { await stale.passed; return { body: snapshot({ pressure_percent: 77 }) } },
    'PATCH /settings': async ({ body }) => {
      await saving.passed
      return { body: settings(body.memory_limit_mib, 'committed') }
    },
  }, async ({ page, input, save, effective, source, pressure, requests, polls, settled }) => {
    try {
      await sentBy(requests, 'GET /system/memory', () => page.clock.runFor(5000))
      await page.clock.runFor(11_000)
      assert.equal(polls(), 1, 'an unfinished poll must not overlap with the next one')
      await input.fill('640')
      assert.equal((await save()).body.memory_limit_mib, 640)
      saving.open()
      await until(async () => assert.match(await effective.innerText(), /640/))
    } finally {
      saving.open()
      stale.open()
    }
    await settled()
    assert.equal(await input.inputValue(), '640')
    assert.match(await source.innerText(), /手动设置/)
    assert.match(await effective.innerText(), /640/)
    assert.doesNotMatch(await pressure.innerText(), /77/)
    await input.fill('641')
    assert.equal((await save()).body.revision, 'committed')
  })
})

test('only visible gateway and status sections poll the lightweight endpoint every five seconds', () => open({}, async ({
  page, requests, input, section, polls, advance, settled, summary,
}) => {
  const full = () => requests.filter(r => r.path === '/system/status' || r.path === '/settings').length
  const initial = full()
  const hidden = value => page.evaluate(hidden => {
    Object.defineProperty(document, 'hidden', { configurable: true, value: hidden })
    document.dispatchEvent(new Event('visibilitychange'))
  }, value)
  await input.fill('375')
  await advance(4999)
  assert.equal(polls(), 0)
  await advance(1)
  assert.equal(polls(), 1)
  await hidden(true)
  await advance(12_000)
  assert.equal(polls(), 1)
  await sentBy(requests, 'GET /system/memory', () => hidden(false))
  await settled()
  assert.equal(await input.inputValue(), '375')
  await section('日志保留')
  await advance(12_000)
  assert.equal(polls(), 2)
  await section('系统状态')
  await settled()
  assert.equal(await summary.isVisible(), true)
  assert.equal(await input.count(), 0)
  const beforeRefresh = polls()
  await page.locator('.settings-section .panel-header button').click()
  await settled()
  assert.equal(polls(), beforeRefresh + 1)
  const active = polls()
  await advance(5000)
  assert.equal(polls(), active + 1)
  assert.equal(full(), initial + 1)
  await section('网关设置')
  assert.equal(await input.inputValue(), '375')
  await button(page.locator('.sidebar'), 'API 探测').click()
  await page.getByRole('heading', { level: 1, name: 'API 探测' }).waitFor()
  await settled()
  const inactive = polls()
  await advance(11_000)
  assert.equal(polls(), inactive)
}))

test('a failed poll and an incomplete response retain the last reading and allow a manual retry', () => {
  let next = failure
  return open({ 'GET /system/memory': () => next }, async ({ input, requests, refresh, pressure, advance, settled, summary }) => {
    await input.fill('257')
    await advance(5000)
    assert.match(await pressure.innerText(), /14(?:\.0)?\s*%/)
    assert.match(await summary.innerText(), /失败|上次|未更新/)
    next = { body: snapshot({ active: null, pressure_percent: 59 }) }
    await advance(5000)
    assert.match(await pressure.innerText(), /14(?:\.0)?\s*%/)
    // pressure_percent is already a percentage, even between zero and one.
    next = { body: snapshot({ pressure_percent: 0.5, limit_bytes: 10_800 * MiB, host_bytes: 27_000 * MiB }) }
    await sentBy(requests, 'GET /system/memory', () => refresh.click())
    await settled()
    assert.equal(await pressure.innerText(), '0.5%')
    assert.doesNotMatch(await summary.innerText(), /失败|上次|未更新/)
    assert.equal(await input.inputValue(), '257')
  })
})

async function english(page) {
  await page.locator('.topbar .display-trigger').click()
  const dialog = page.getByRole('dialog')
  await dialog.locator('[data-preference=language]').selectOption('en')
  await button(dialog, 'Done').click()
  await dialog.waitFor({ state: 'detached' })
}

async function fits(page) {
  await page.evaluate(() => document.fonts.ready)
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), true)
  const overflow = await page.locator('[data-memory-settings], [data-memory-summary], [data-memory-summary] :is(strong, small, dt, dd)').evaluateAll(nodes =>
    nodes.filter(node => node.clientWidth && node.scrollWidth > node.clientWidth + 1).map(node => node.tagName))
  assert.deepEqual(overflow, [])
}

for (const width of [1440, 390]) {
  test('live zero and above-limit readings fit both languages at ' + width, () => {
    const empty = snapshot({
      source: 'fallback', limit_bytes: 256 * MiB, pressure_percent: 0, active: 0, executing: 0, uploading: 0,
      working_bytes: 0, committed_bytes: 0, response_bytes: 0, held_bytes: 0, reserved_bytes: 0,
      host_bytes: undefined, rss_bytes: undefined, go_limit_bytes: undefined,
    })
    const full = snapshot({
      memory_limit_mib: 1024, clamped: true, source: 'cgroup', limit_bytes: 576 * MiB,
      cgroup_bytes: 640 * MiB, pressure_percent: 127, state: 'critical', committed_bytes: 731 * MiB,
      held_bytes: 151 * MiB, reserved_bytes: 580 * MiB, peak_bytes: 735 * MiB,
      single_request_bytes: 320 * MiB, pressure_gc: 2, too_large: 3, peak_waiting: 17,
    })
    return open({
      'GET /settings': () => ({ body: { ...settings(), memory: empty } }),
      'GET /system/memory': () => ({ body: full }),
    }, async ({ content, page, input, summary, pressure, source, effective, section, advance, settled }) => {
      const controls = content.locator('[data-memory-settings]')
      assert.match(await controls.innerText(), /内存上限/)
      assert.equal(await input.getAttribute('placeholder'), '自动')
      assert.match(await pressure.innerText(), /^0(?:\.0)?\s*%/)
      assert.match(await source.innerText(), /安全回退/)
      assert.match(await source.innerText(), /自动/)
      assert.match(await summary.innerText(), /0 MiB/)
      assert.doesNotMatch(await summary.textContent(), /生图|单请求内存上限|排队触发的 GC/)
      await fits(page)
      await input.fill('1048576')
      await advance(5000)
      assert.match(await pressure.innerText(), /127(?:\.0)?\s*%/)
      assert.match(await source.innerText(), /容器限制/)
      assert.match(await effective.innerText(), /576/)
      assert.match(await summary.innerText(), /已保存 1,?024 MiB/)
      assert.match(await summary.innerText(), /紧张/)
      await summary.locator('summary').click()
      assert.match(await summary.innerText(), /单请求内存上限\s+320 MiB/)
      assert.match(await summary.innerText(), /排队触发的 GC\s+2/)
      await button(summary, '了解单请求内存上限').click()
      assert.match(await page.getByRole('tooltip').innerText(), /生图.*48 MiB.*413/)
      await page.keyboard.press('Escape')
      await fits(page)
      await english(page)
      assert.match(await controls.innerText(), /Memory limit/)
      assert.equal(await input.getAttribute('placeholder'), 'Automatic')
      assert.equal(await input.inputValue(), '1048576')
      assert.match(await source.innerText(), /Container limit/)
      await fits(page)
      await section('System status')
      await settled()
      assert.equal(await input.count(), 0)
      assert.equal(await summary.isVisible(), true)
      assert.match(await pressure.innerText(), /127(?:\.0)?\s*%/)
      assert.match(await source.innerText(), /Container limit/)
      assert.match(await summary.innerText(), /Saved 1,?024 MiB/)
      assert.match(await summary.innerText(), /Critical/)
      const details = summary.locator('details')
      if (!await details.evaluate(node => node.open)) await details.locator('summary').click()
      assert.match(await details.innerText(), /Peak committed\s+735 MiB/)
      assert.match(await details.innerText(), /Response buffers\s+2 MiB/)
      assert.match(await details.innerText(), /Per-request limit\s+320 MiB/)
      assert.match(await details.innerText(), /Queue-triggered GC\s+2/)
      assert.match(await details.innerText(), /Peak queue length\s+17/)
      assert.match(await details.innerText(), /Requests over the limit\s+3/)
      await button(details, 'About Per-request limit').click()
      assert.match(await page.getByRole('tooltip').innerText(), /Image generation.*48 MiB.*413/)
      await page.keyboard.press('Escape')
      await fits(page)
    }, width)
  })
}

test('an import preview distinguishes a manual MiB limit from automatic sizing in both languages', () => {
  const file = { version: 1, settings: { memory_limit_mib: 0 } }
  const changes = [{ field: 'memory_limit_mib', current: 320, incoming: 0 }]
  let current = settings(320)
  return open({
    'GET /settings': () => ({ body: current }),
    'POST /config/import/preview': () => ({ body: { revision: 'preview', add: [], modify: [], conflicts: [], settings_changes: changes } }),
    'POST /config/import/apply': () => { current = settings(0, 'applied'); return { body: { ok: true } } },
  }, async ({ page, content, requests, section, settled, input }) => {
    await section('配置导入 / 导出')
    await content.locator('input[type=file]').setInputFiles({ name: 'memory.json', mimeType: 'application/json', buffer: Buffer.from(JSON.stringify(file)) })
    const result = await sentBy(requests, 'POST /config/import/preview', () => button(content, '生成差异预览').click())
    assert.deepEqual(result.body, file)
    await settled()
    const row = content.locator('.import-preview li')
    assert.match(await row.textContent(), /内存上限.*320\s*MiB.*自动/)
    await english(page)
    assert.match(await row.textContent(), /Memory limit.*320\s*MiB.*Automatic/)
    await fits(page)
    const apply = await sentBy(requests, 'POST /config/import/apply', () => button(content, 'Confirm and apply').click())
    assert.deepEqual(apply.body, { revision: 'preview', decisions: {}, config: file })
    await settled()
    await section('Gateway')
    assert.equal(await input.inputValue(), '')
  }, 390)
})

test('unfinished digits survive a section switch without selecting automatic', () => open({
  'GET /settings': () => ({ body: settings(128) }),
}, async ({ input, section, requests, content, settled }) => {
  await input.selectText()
  await input.pressSequentially('1e')
  await section('日志保留')
  await section('网关设置')
  assert.equal(await input.inputValue(), '1e')
  assert.equal(await input.evaluate(field => field.checkValidity()), false)
  await button(content, '保存网关设置').click()
  await settled()
  assert.equal(requests.filter(r => r.method === 'PATCH').length, 0)
  await input.fill('')
  assert.equal(await input.evaluate(field => field.checkValidity()), true)
}))

test('consecutive settings responses without readings invalidate a pre-save poll', () => {
  const slow = gate()
  let calls = 0
  return open({
    'GET /settings': () => ({ body: { ...settings(128), memory: null } }),
    'GET /system/memory': async () => {
      const id = ++calls
      if (id === 2) await slow.passed
      return { body: settings(id < 3 ? 128 : 256).memory }
    },
    'PATCH /settings': () => ({ body: { ...settings(256, 's-2'), memory: null } }),
  }, async ({ page, requests, input, save, effective, settled }) => {
    try {
      assert.match(await effective.innerText(), /128/)
      await sentBy(requests, 'GET /system/memory', () => page.clock.runFor(5000))
      await input.fill('256')
      await save()
      await until(async () => assert.match(await effective.innerText(), /256/))
    } finally { slow.open() }
    await settled()
    assert.equal(calls, 3)
    assert.match(await effective.innerText(), /256/)
  })
})

test('a rolled back server stops polling and offers a retry without discarding edits', () => {
  let next = { status: 404, body: { error: 'not found' } }
  return open({ 'GET /system/memory': () => next }, async ({ input, summary, refresh, polls, advance, settled }) => {
    await input.fill('192')
    await advance(5000)
    assert.match(await summary.innerText(), /重新加载页面/)
    await advance(15000)
    assert.equal(polls(), 1)
    assert.equal(await input.inputValue(), '192')
    next = { body: snapshot() }
    await refresh.click()
    await settled()
    assert.equal(polls(), 2)
    assert.doesNotMatch(await summary.innerText(), /重新加载页面/)
    await advance(5000)
    assert.equal(polls(), 3)
  })
})

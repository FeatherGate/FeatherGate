// Behaviour of the shipped Routes and Providers pages. Writes are compared as whole bodies,
// because an extra or missing field changes what a route inherits.
import assert from 'node:assert/strict'
import { after, before, test } from 'node:test'
import { alert, capabilities, health, list, NOW, paidRoute, provider, providerModel, route } from './admin.fixture.mjs'
import { labelled, launch, sentBy, until, withConsole } from './harness.mjs'

let browser
before(async () => { browser = await launch() })
after(() => browser?.close())

const INHERIT = Object.fromEntries(['chat', 'streaming', 'tools', 'reasoning', 'input_text', 'input_image', 'input_audio', 'output_text', 'output_image'].map(name => [name, null]))
const UNCHANGED = {
  provider_model_id: 41, route_alias: 'route-alpha', enabled: true, public_visible: true, cost_type: 'unknown', input_price_nano: null, output_price_nano: null, pricing: {},
  capability_overrides: INHERIT, context_window_tokens: null, max_output_tokens: null, supported_reasoning_efforts: null, reasoning_effort_map: null,
  connect_timeout_sec: null, first_token_timeout_sec: null, total_timeout_sec: null,
}
const failure = (status, message) => () => ({ status, body: { error: message } })

function tools(page, requests) {
  return {
    page, requests,
    sent: (match, action) => sentBy(requests, match, action),
    cells: rows => rows.evaluateAll(items => items.map(row => [...row.cells].map(cell => cell.textContent))),
    closed: () => until(async () => assert.equal(await page.getByRole('dialog').count(), 0)),
    // Accepts the next confirmation and returns its text.
    confirm: async action => {
      const asked = page.waitForEvent('dialog').then(async dialog => { const text = dialog.message(); await dialog.accept(); return text })
      await action()
      return asked
    },
  }
}

const routesPage = ({ items = [route()], report = { items: [health()], alerts: [] }, api = {}, hash = '#/routes', timezoneId }, body) => withConsole(browser, {
  hash, timezoneId, now: NOW, routes: { 'GET /routes': list(...items), 'GET /route-health': () => ({ body: report }), ...api },
}, async ({ page, requests }) => {
  const rows = page.locator('main table tbody tr')
  await until(async () => assert.doesNotMatch(await page.locator('main').textContent(), /正在读取/))
  const t = tools(page, requests)
  await body({ ...t, rows: () => t.cells(rows), aliases: () => page.locator('.gw-route-cell strong').allTextContents() })
})

const outside = page => page.locator('.modal-backdrop').last().click({ position: { x: 5, y: 5 } })

async function pricesFollowSwitches(dialog) {
  await labelled(dialog, '费用类型').selectOption('paid')
  const top = locator => locator.evaluate(element => element.getBoundingClientRect().top)
  const tops = [await top(dialog.locator('.toggle-grid')), await top(labelled(dialog, '费用类型')), await top(labelled(dialog, '输入价格'))]
  assert.deepEqual(tops, tops.toSorted((a, b) => a - b))
}

test('route rows show state, limits, prices and capabilities', () => routesPage({
  items: [
    paidRoute({
      pricing: { cached_input_price_nano: 200_000_000, cache_write_price_nano: 2_500_000_000, long_context_threshold_tokens: 200_000, long_context_input_multiplier_milli: 2000 },
      capabilities: capabilities({ output_image: 'supported', tools: 'unsupported' }),
    }),
    route({ id: 22, route_alias: 'route-minute', cost_type: 'paid', pricing: { audio_minute_price_nano: 6_000_000 }, public_visible: false, context_window_tokens: null, max_output_tokens: null }),
    route({ id: 23, route_alias: 'route-off', cost_type: 'free', enabled: false }),
  ],
  report: { items: [health({ health: 'degraded', missing_streak: 2, cooldown_until: '2026-12-20T11:00:00Z', cooldown_reason: 'rate_limited' }), health({ route_id: 22, health: 'unknown' })], alerts: [] },
}, async ({ page, rows }) => {
  assert.deepEqual(await rows(), [
    ['route-alphaprovider-one·upstream-alpha', '启用公开目录 · 连续缺失 2 次 · 调用异常冷却中至 19:00（上游限流）', '128K输出 8.19K', '$2 / $10缓存 $0.2 · 写入 $2.5>200K ×2 / ×1', '文流工思图音绘', '测试生图编辑删除'],
    ['route-minuteprovider-one·upstream-alpha', '启用仅组内目录 · 可用 · 无近期样本', '—输出 —', '付费 · 未设价格音频 $0.006/分钟', '文流工思图音绘', '测试编辑删除'],
    ['route-offprovider-one·upstream-alpha', '停用公开目录 · 可用 · 无近期样本', '128K输出 8.19K', '免费', '文流工思图音绘', '测试编辑删除'],
  ])
  assert.deepEqual(await page.locator('.gw-caps').first().locator('span').evaluateAll(tiles => tiles.map(tile => tile.title)), [
    '文本对话：支持', '流式输出：支持', '工具调用：不支持', '推理/思考：支持', '图像输入：未知', '语音输入：未知', '图像输出：支持',
  ])
  assert.equal(await page.getByRole('link', { name: '生图' }).getAttribute('href'), '#/playground?route=21&output=image')
}))

test('search, provider filter and a ?q= link narrow the list together', () => routesPage({
  hash: '#/routes?q=beta', items: [route(), route({ id: 22, route_alias: 'route-beta' }), route({ id: 23, route_alias: 'other-beta', provider_name: 'provider-two' })],
}, async ({ page, rows, aliases }) => {
  const search = page.getByRole('searchbox', { name: '搜索 Route' })
  assert.equal(await search.inputValue(), 'beta')
  assert.deepEqual(await aliases(), ['route-beta', 'other-beta'])
  await page.getByRole('combobox', { name: '筛选 Provider' }).selectOption('provider-two')
  assert.deepEqual(await aliases(), ['other-beta'])
  await search.fill('nothing')
  assert.deepEqual(await rows(), [['没有匹配的 Route。']])
}))

test('incidents list open ones first, and a failed health read keeps the routes usable', async () => {
  await routesPage({
    timezoneId: 'America/New_York',
    report: { items: [], alerts: [
      alert({ id: 1, recovered_at: '2026-12-20T09:00:00Z', closed_at: '2026-12-20T09:00:00Z' }),
      alert({ id: 2, kind: 'catalog_missing', upstream_model: 'upstream-beta' }), alert({ id: 3, fallback_hidden_failures: 4 }),
    ] },
  }, async ({ page }) => {
    assert.equal(await page.getByRole('heading', { name: '路由告警' }).textContent(), '路由告警 · 2 条处理中')
    assert.deepEqual(await page.locator('.gw-incident-list li').allTextContents(), [
      'provider-one / upstream-beta告警中 · 上游目录缺失 · 2026/12/20 16:00:00',
      'provider-one / upstream-alpha告警中 · 实际调用持续失败 · 15 / 20 次尝试失败（4 次发生于最终成功的请求） · 2026/12/20 16:00:00',
      'provider-one / upstream-alpha已恢复 2026/12/20 17:00:00 · 实际调用持续失败 · 15 / 20 次尝试失败 · 2026/12/20 16:00:00',
    ])
  })
  await routesPage({ api: { 'GET /route-health': failure(500, 'synthetic health failure') } }, async ({ page, aliases }) => {
    assert.deepEqual(await aliases(), ['route-alpha'])
    assert.equal(await page.locator('.gw-panel-note').textContent(), 'synthetic health failure')
  })
})

async function savedRoute(item, edit = async () => {}) {
  let sent
  await routesPage({ items: [item], api: { 'PATCH /routes/21': () => ({ body: item }) } }, async t => {
    await t.page.getByRole('button', { name: '编辑' }).click()
    await edit({ ...t, field: name => labelled(t.page.getByRole('dialog'), name) })
    sent = await t.sent('PATCH /routes/21', () => t.page.getByRole('button', { name: '保存 Route' }).click())
    await t.closed()
  })
  const { revision, ...body } = sent.body
  assert.equal(revision, item.revision)
  return body
}

test('saving an untouched route keeps every inherited value inherited', async () => {
  assert.deepEqual(await savedRoute(route()), UNCHANGED)
  assert.deepEqual(await savedRoute(paidRoute({ connect_timeout_sec: 5, first_token_timeout_sec: 30, total_timeout_sec: 600 })), {
    ...UNCHANGED, cost_type: 'paid', input_price_nano: 2_000_000_000, output_price_nano: 10_000_000_000, pricing: { cached_input_price_nano: 200_000_000 },
    connect_timeout_sec: 5, first_token_timeout_sec: 30, total_timeout_sec: 600,
  })
  const manual = route({
    context_window_tokens: 64_000, capability_overrides: { ...INHERIT, tools: 'unsupported' },
    metadata_sources: { ...route().metadata_sources, context_window: 'manual', reasoning_efforts: 'manual' },
  })
  const overrides = { capability_overrides: { ...INHERIT, tools: 'unsupported' }, context_window_tokens: 64_000, supported_reasoning_efforts: ['low', 'high'] }
  assert.deepEqual(await savedRoute(manual), { ...UNCHANGED, ...overrides })
  // Restoring upstream defaults drops the same overrides.
  assert.deepEqual(await savedRoute(manual, ({ page }) => page.getByRole('button', { name: '恢复上游默认' }).click()), UNCHANGED)
})

test('edited prices, capabilities, limits and reasoning levels are sent as overrides', async () => {
  assert.deepEqual(await savedRoute(route(), async ({ page, field }) => {
    await field('Route 别名').fill('renamed')
    await field('费用类型').selectOption('paid')
    for (const [name, value] of [
      ['输入价格', '1.25'], ['输出价格', '5'], ['缓存命中输入价格', '0.125'], ['缓存写入价格', '1.5'], ['音频输入价格', '3'], ['音频时长价格', '0.006'],
      ['长上下文阈值', '200000'], ['长上下文输入倍率', '2'], ['长上下文输出倍率', '1.5'], ['上下文窗口', '64000'],
      ['Connect', '5'], ['切换线路前等待', '30'], ['最长总时长', '7200'],
    ]) await field(name).fill(value)
    await field('文字对话').selectOption('unsupported')
    await field('图片输出').selectOption('supported')
    const dialog = page.getByRole('dialog')
    await dialog.getByRole('checkbox', { name: 'xhigh', exact: true }).check()
    await dialog.getByRole('checkbox', { name: 'low', exact: true }).uncheck()
    await field('发给上游').last().selectOption('max')
  }), {
    ...UNCHANGED, route_alias: 'renamed', cost_type: 'paid', input_price_nano: 1_250_000_000, output_price_nano: 5_000_000_000,
    pricing: {
      cached_input_price_nano: 125_000_000, cache_write_price_nano: 1_500_000_000, audio_input_price_nano: 3_000_000_000, audio_minute_price_nano: 6_000_000,
      long_context_threshold_tokens: 200_000, long_context_input_multiplier_milli: 2000, long_context_output_multiplier_milli: 1500,
    },
    capability_overrides: { ...INHERIT, chat: 'unsupported', input_text: 'unsupported', output_text: 'unsupported', output_image: 'supported' },
    context_window_tokens: 64_000, supported_reasoning_efforts: ['high', 'xhigh'], reasoning_effort_map: { high: 'high', xhigh: 'max' },
    connect_timeout_sec: 5, first_token_timeout_sec: 30, total_timeout_sec: 7200,
  })
})

test('the switches stay in place when the cost type changes', () => routesPage({}, async ({ page }) => {
  await page.getByRole('button', { name: '编辑' }).click()
  const dialog = page.getByRole('dialog')
  const top = () => dialog.locator('.toggle-grid').evaluate(element => element.offsetTop)
  const before = await top()
  for (const type of ['free', 'paid', 'unknown']) {
    await labelled(dialog, '费用类型').selectOption(type)
    assert.equal(await labelled(dialog, '输入价格').count(), type === 'paid' ? 1 : 0)
    assert.equal(await top(), before)
  }
  await pricesFollowSwitches(dialog)
}))

test('a change of what a route inherits is kept even when the value looks the same', () => routesPage({
  items: [route({ metadata_sources: { context_window: 'manual' }, upstream_defaults: route() })],
}, async ({ page, closed }) => {
  const dialog = page.getByRole('dialog')
  const open = () => page.getByRole('button', { name: '编辑' }).click()
  await open()
  await dialog.getByRole('button', { name: '恢复上游默认' }).click()
  await page.keyboard.press('Escape')
  assert.equal(await dialog.count(), 1)
  await dialog.getByRole('button', { name: '取消' }).click()
  await closed()
  // Emptying an inherited limit saves nothing new, but the field has changed.
  await open()
  const limit = labelled(dialog, '最大输出')
  const inherited = await limit.inputValue()
  assert.notEqual(inherited, '')
  await limit.fill('')
  await page.keyboard.press('Escape')
  await outside(page)
  assert.equal(await limit.inputValue(), '')
  await dialog.getByRole('button', { name: '取消' }).click()
  await closed()
  // A timeout typed back to what it was changes nothing.
  await open()
  await labelled(dialog, '最长总时长').fill('60')
  await labelled(dialog, '最长总时长').fill('')
  await page.keyboard.press('Escape')
  await closed()
}))

test('only what the route dialog shows counts as an unsaved change', () => routesPage({
  items: [route({ supported_reasoning_efforts: null, reasoning_effort_map: null })],
}, async ({ page, closed }) => {
  const dialog = page.getByRole('dialog')
  const field = name => labelled(dialog, name)
  const known = field('设置思考档位列表')
  await page.getByRole('button', { name: '编辑' }).click()
  // The levels stay editable while their list is switched off.
  await field('xhigh').check()
  await known.uncheck()
  await field('发给上游').selectOption('max')
  await page.keyboard.press('Escape')
  await outside(page)
  assert.equal(await field('发给上游').inputValue(), 'max')
  await dialog.getByRole('button', { name: '取消' }).click()
  await closed()
  // A price that is hidden again is not saved.
  await page.getByRole('button', { name: '编辑' }).click()
  await field('费用类型').selectOption('paid')
  await field('输入价格').fill('1')
  await field('费用类型').selectOption('unknown')
  await page.keyboard.press('Escape')
  await closed()
}))

test('deleting a route names the groups it leaves', () => {
  let items = [route()]
  return routesPage({
    api: {
      'GET /routes': () => ({ body: { items } }), 'GET /routes/21/references': () => ({ body: { affected_groups: ['general-chat', 'backup'] } }),
      'DELETE /routes/21': () => { items = []; return { status: 204 } },
    },
  }, async ({ page, aliases, sent, confirm }) => {
    const { query } = await sent('DELETE /routes/21', async () => assert.equal(await confirm(() => page.getByRole('button', { name: '删除' }).click()), '删除 Route「route-alpha」？\n将从这些组移除：general-chat、backup\nModel Group 本身不会被删除。'))
    assert.deepEqual(query, { confirm: 'true' })
    await until(async () => assert.deepEqual(await aliases(), []))
    assert.equal(await page.locator('main .form-error').count(), 0)
  })
})

const providersPage = ({ items = [provider()], models = [providerModel()], api = {} }, body) => withConsole(browser, {
  hash: '#/providers', now: NOW,
  routes: { 'GET /providers': typeof items === 'function' ? items : list(...items), 'GET /routes': list(route()), 'GET /providers/31/models': typeof models === 'function' ? models : list(...models), ...api },
}, async ({ page, requests }) => {
  const table = page.locator('main > div > div > section.panel tbody tr, main section.panel tbody tr')
  await until(async () => assert.doesNotMatch(await page.locator('main').textContent(), /正在读取/))
  const t = tools(page, requests)
  await body({
    ...t, rows: () => t.cells(table),
    openModels: async () => {
      await page.getByRole('button', { name: '模型', exact: true }).first().click()
      const dialog = page.getByRole('dialog', { name: 'provider-one · 已发现模型' })
      await dialog.locator('tbody tr').first().waitFor()
      return dialog
    },
  })
})

test('provider rows show credentials, counts and the last sync failure', () => providersPage({
  items: [provider({ model_owner: 'team-a' }), provider({ id: 32, name: 'provider-two', status: 'pending_config', api_key_masked: '', note: '', auto_sync: false, last_sync_error: ` ${'x'.repeat(200)} ` })],
}, async ({ page, rows }) => {
  assert.deepEqual(await rows(), [
    ['provider-one同步来源：team-a主线路', 'openaihttps://one.invalid/v1', '就绪sk-…one1', '3 / 2', '12/20 04:00下次 12/21 04:00', '模型同步编辑删除'],
    ['provider-two无备注', 'openaihttps://one.invalid/v1', '待配置未配置', '3 / 2', `同步失败 12/20 04:00${'x'.repeat(159)}…下次 12/21 04:00`, '模型同步编辑删除'],
  ])
  assert.deepEqual(await page.locator('.summary-strip > div').allTextContents(), ['Provider 总数2', '已就绪1', '每日自动同步1', '同步失败1'])
}))

test('creating and editing a provider sends only the fields that apply', () => providersPage({
  api: { 'POST /providers': () => ({ status: 201, body: { sync_error: 'catalog unavailable' } }), 'PATCH /providers/31': () => ({ body: {} }) },
}, async ({ page, sent, closed }) => {
  const field = name => labelled(page.getByRole('dialog'), name)
  await page.getByRole('button', { name: '添加 Provider' }).click()
  await field('名称').fill('new provider')
  await field('URL 预设').selectOption({ label: 'DeepSeek 官方' })
  await field('API Key').fill('synthetic-key')
  await field('模型名称').fill('manual-model')
  const save = page.getByRole('button', { name: '保存并探测' })
  assert.deepEqual((await sent('POST /providers', () => save.click())).body, {
    name: 'new provider', protocol: 'openai', base_url: 'https://api.deepseek.com', api_key: 'synthetic-key', model: 'manual-model', note: '', auto_sync: true, model_owner: '',
  })
  await closed()
  assert.equal(await page.locator('main .inline-warning').textContent(), 'Provider 与手工模型已保存，但目录探测失败：catalog unavailable')
  await page.getByRole('button', { name: '编辑' }).click()
  await field('备注').fill('changed')
  // A blank key means "keep the stored one", so it must not be sent.
  assert.deepEqual((await sent('PATCH /providers/31', () => save.click())).body, {
    revision: 'provider-initial', name: 'provider-one', protocol: 'openai', base_url: 'https://one.invalid/v1', note: 'changed', auto_sync: true, model_owner: '',
  })
}))

test('a dialog with unsaved changes closes only by its buttons', () => providersPage({}, async ({ page, closed }) => {
  const dialog = page.getByRole('dialog')
  const open = () => page.getByRole('button', { name: '编辑' }).click()
  const note = labelled(dialog, '备注')
  await open()
  await outside(page)
  await closed()
  for (const leave of [() => dialog.getByRole('button', { name: '取消' }).click(), () => dialog.getByRole('button', { name: '关闭' }).click()]) {
    await open()
    assert.equal(await note.inputValue(), '主线路')
    await note.fill('changed')
    await outside(page)
    await page.keyboard.press('Escape')
    assert.equal(await note.inputValue(), 'changed')
    await leave()
    await closed()
  }
  // Back to the saved text there is nothing to lose.
  await open()
  await note.fill('changed')
  await note.fill('主线路')
  await page.keyboard.press('Escape')
  await closed()
}))

test('Escape closes only the topmost dialog', () => providersPage({
  models: [providerModel({ id: 42, upstream_model: 'upstream-new' })], api: { 'POST /providers/31/models/42/refresh-metadata': () => ({ body: providerModel({ id: 42, upstream_model: 'upstream-new' }) }) },
}, async ({ page, openModels, sent }) => {
  const models = await openModels()
  await sent('POST /providers/31/models/42/refresh-metadata', () => models.getByRole('button', { name: '启用', exact: true }).click())
  const enable = page.getByRole('dialog', { name: '启用模型 · upstream-new' })
  await enable.waitFor()
  await pricesFollowSwitches(enable)
  await labelled(enable, '输入价格').fill('1')
  await labelled(enable, '费用类型').selectOption('unknown')
  await labelled(enable, '最大输出').fill('')
  await page.keyboard.press('Escape')
  await outside(page)
  assert.equal(await labelled(enable, '最大输出').inputValue(), '')
  await enable.getByRole('button', { name: '恢复上游默认' }).click()
  const known = enable.locator('label', { hasText: '思考档位列表' }).locator('input')
  await known.uncheck()
  await page.keyboard.press('Escape')
  assert.equal(await known.isChecked(), false)
  await known.check()
  await labelled(enable, 'xhigh').check()
  await page.keyboard.press('Escape')
  await labelled(enable, 'xhigh').uncheck()
  await page.keyboard.press('Escape')
  await enable.waitFor({ state: 'detached' })
  assert.equal(await models.count(), 1)
}))

test('discovered models are found by their upstream name', () => providersPage({
  items: [provider(), provider({ id: 32, name: 'provider-two' })],
  models: ['Alpha-Chat', 'alpha-mini', 'beta'].map((upstream_model, index) => providerModel({ id: 41 + index, upstream_model })),
  api: { 'GET /providers/32/models': list(providerModel({ id: 51, upstream_model: 'gamma' })) },
}, async ({ page, openModels }) => {
  const dialog = page.getByRole('dialog')
  const names = () => dialog.locator('tbody td:first-child > code').allTextContents()
  const search = dialog.getByRole('searchbox', { name: '搜索上游模型名称' })
  await openModels()
  await search.fill(' ALPHA ')
  assert.deepEqual(await names(), ['Alpha-Chat', 'alpha-mini'])
  assert.equal(await dialog.locator('.model-search').textContent(), '匹配 2 / 3 个模型')
  await search.fill('nothing')
  assert.equal(await dialog.locator('.empty-cell').textContent(), '没有名称包含“nothing”的模型。')
  await dialog.getByRole('button', { name: '关闭' }).first().click()
  await page.getByRole('button', { name: '模型', exact: true }).last().click()
  await until(async () => assert.deepEqual(await names(), ['gamma']))
  assert.equal(await search.inputValue(), '')
}))

test('a model name typed by hand survives everything but leaving, and a late answer for another provider', () => {
  let answer = { status: 409, body: { error: 'synthetic conflict' } }
  let gate
  return providersPage({
    items: [provider(), provider({ id: 32, name: 'provider-two' })],
    api: {
      'GET /providers/32/models': list(providerModel({ id: 51, upstream_model: 'gamma' })),
      'GET /provider-model-cleanup': () => ({ body: { provider_id: 31, min_missing_streak: 5, preview_token: 'snapshot-1', model_count: 0, route_count: 0, group_count: 0, membership_count: 0, items: [] } }),
      'POST /providers/31/models': async () => { await gate; return answer },
    },
  }, async ({ page, openModels, sent, closed }) => {
    const dialog = page.getByRole('dialog')
    const name = labelled(dialog, '手工模型名称')
    const add = () => sent('POST /providers/31/models', () => dialog.getByRole('button', { name: '添加手工模型' }).click())
    const leave = async () => { await page.keyboard.press('Escape'); await outside(page) }
    await openModels()
    await name.fill('manual-model')
    await add()
    await until(async () => assert.equal(await page.locator('main .form-error').first().textContent(), 'synthetic conflict'))
    await leave()
    assert.equal(await name.inputValue(), 'manual-model')
    await sent('GET /provider-model-cleanup', () => dialog.getByRole('button', { name: /^批量清理/ }).click())
    await page.keyboard.press('Escape')
    await until(async () => assert.equal(await name.inputValue(), 'manual-model'))
    answer = { status: 201, body: {} }
    let release
    gate = new Promise(done => { release = done })
    await add()
    await dialog.getByRole('button', { name: '关闭' }).first().click()
    await page.getByRole('button', { name: '模型', exact: true }).last().click()
    const search = dialog.getByRole('searchbox')
    await search.fill('gam')
    await name.fill('manual-model')
    release()
    await until(async () => assert.equal(await dialog.getByRole('button', { name: '添加手工模型' }).isEnabled(), true))
    assert.deepEqual([await search.inputValue(), await name.inputValue()], ['gam', 'manual-model'])
    await page.keyboard.press('Escape')
    await name.fill('')
    await page.keyboard.press('Escape')
    await closed()
  })
})

test('a recorded sync failure is shown on the provider, an unrecorded one as a page error', async () => {
  let failed = false
  await providersPage({
    items: () => ({ body: { items: [failed ? provider({ last_sync_at: '2026-12-20T10:29:00Z', last_sync_error: 'synthetic catalog failure' }) : provider()] } }),
    api: { 'POST /providers/31/sync': () => { failed = true; return { status: 502, body: { error: 'synthetic catalog failure' } } } },
  }, async ({ page, sent, openModels, rows }) => {
    const dialog = await openModels()
    await sent('POST /providers/31/sync', () => dialog.getByRole('button', { name: '立即同步' }).click())
    await until(async () => assert.match(await dialog.locator('.gw-pages-sync-notice').textContent(), /最近一次同步失败 · 12\/20 18:29synthetic catalog failure/))
    assert.match((await rows())[0][4], /^同步失败 12\/20 18:29/)
    assert.equal(await page.locator('main .form-error').count(), 0)
  })
  await providersPage({ api: { 'POST /providers/31/sync': failure(502, 'provider API key is not configured') } }, async ({ page, sent }) => {
    await sent('POST /providers/31/sync', () => page.getByRole('button', { name: '同步', exact: true }).click())
    await until(async () => assert.equal(await page.getByRole('alert').textContent(), 'provider API key is not configured'))
  })
})

const documented = {
  source: 'official_documentation', model: 'upstream-new', unit: 'usd_per_million_tokens', cost_type: 'paid', input_price_nano: 1_250_000_000, output_price_nano: 10_000_000_000,
  cached_input_price_nano: 125_000_000, url: 'https://developers.openai.com/api/docs/models/upstream-new', fetched_at: '2026-12-19T00:00:00Z',
}

test('the model dialog links existing routes and describes where metadata came from', () => providersPage({
  models: [
    providerModel({ route: route() }),
    providerModel({ id: 42, upstream_model: 'upstream-new', missing_streak: 4, last_seen_at: null, metadata: { gateway_documented_profile: { source: 'official_documentation', url: documented.url, fetched_at: documented.fetched_at } } }),
    providerModel({ id: 43, upstream_model: 'manual', source: 'manual', supported_reasoning_efforts: null, context_window_tokens: null }),
  ],
}, async ({ openModels, cells }) => {
  const dialog = await openModels()
  assert.deepEqual(await cells(dialog.locator('tbody tr')), [
    ['upstream-alphaRouteroute-alpha', '上游目录', '128k输出 8,192', 'low · high', '可用', '12/20 04:00', '取消启用'],
    ['upstream-new', '官方文档自动同步查看官方原文抓取 2026/12/19 08:00:00', '128k输出 8,192', 'low · high', '不可用连续缺失 4 次', '—', '启用删除缺失模型'],
    ['manual', '手工', '未知输出 8,192', '未知', '可用', '12/20 04:00', '启用'],
  ])
  assert.equal(await dialog.locator('.gw-model-route').getAttribute('href'), '#/routes?q=route-alpha')
  assert.equal(await dialog.getByText('抓取 2026/12/19 08:00:00', { exact: true }).getAttribute('title'), documented.fetched_at)
}))

test('enabling a model prefills documented prices and sends only what differs from discovery', async () => {
  const model = providerModel({ id: 42, upstream_model: 'upstream-new', metadata: { gateway_documented_pricing: documented } })
  await providersPage({
    // Only the refreshed model has the current price, so using the listed one would show here.
    models: [{ ...model, metadata: { gateway_documented_pricing: { ...documented, input_price_nano: 900_000_000 } } }], api: { 'POST /providers/31/models/42/refresh-metadata': () => ({ body: model }), 'POST /routes': () => ({ status: 201, body: route() }) },
  }, async ({ page, openModels, sent }) => {
    // The same UTC fetch is on the previous calendar day in New York.
    await page.locator('.display-trigger').click()
    await page.locator('select[data-preference="zone"]').selectOption('America/New_York')
    await page.getByRole('button', { name: '完成', exact: true }).click()
    const enable = (await openModels()).getByRole('button', { name: '启用', exact: true })
    await sent('POST /providers/31/models/42/refresh-metadata', () => enable.click())
    const dialog = page.getByRole('dialog', { name: '启用模型 · upstream-new' })
    const field = name => labelled(dialog, name)
    const create = dialog.getByRole('button', { name: '创建 Route' })
    assert.equal(await dialog.getByText('抓取 2026/12/18 19:00:00', { exact: true }).getAttribute('title'), documented.fetched_at)
    assert.match(await dialog.textContent(), /已填入官方价格（USD \/ 百万 tokens）：缓存命中 \$0\.125，可修改。/)
    await field('下游 model ID').fill('route-alpha')
    assert.match(await dialog.getByRole('alert').textContent(), /该别名已被 provider-one \/ upstream-alpha 使用/)
    assert.equal(await create.isDisabled(), true)
    await field('下游 model ID').fill('route-new')
    await field('tools').selectOption('unsupported')
    await field('最长总时长').fill('600')
    assert.deepEqual((await sent('POST /routes', () => create.click())).body, {
      ...UNCHANGED, provider_model_id: 42, route_alias: 'route-new', public_visible: false, cost_type: 'paid', input_price_nano: 1_250_000_000, output_price_nano: 10_000_000_000,
      pricing: { cached_input_price_nano: 125_000_000 }, capability_overrides: { ...INHERIT, tools: 'unsupported' }, total_timeout_sec: 600,
    })
  })
})

test('a model is still enabled when the dialog is closed early', async () => {
  for (const succeeds of [true, false]) {
    const model = providerModel({ id: 42, upstream_model: 'upstream-new' })
    let enabled = false
    let release
    const gate = new Promise(done => { release = done })
    await providersPage({ models: () => ({ body: { items: [{ ...model, route: enabled ? route() : null }] } }), api: {
      'POST /providers/31/models/42/refresh-metadata': () => ({ body: model }),
      'POST /routes': async () => { await gate; enabled = succeeds; return succeeds ? { status: 201, body: route() } : { status: 409, body: { error: 'synthetic conflict' } } },
    } }, async ({ page, openModels, sent }) => {
      const models = await openModels()
      await sent('POST /providers/31/models/42/refresh-metadata', () => models.getByRole('button', { name: '启用', exact: true }).click())
      const dialog = page.getByRole('dialog', { name: '启用模型 · upstream-new' })
      await labelled(dialog, '下游 model ID').fill('route-new')
      await sent('POST /routes', () => dialog.getByRole('button', { name: '创建 Route' }).click())
      await dialog.getByRole('button', { name: '取消' }).click()
      release()
      if (succeeds) await models.getByRole('button', { name: '取消启用' }).waitFor()
      else await until(async () => assert.equal(await page.locator('main .form-error').first().textContent(), '「route-new」没有保存：synthetic conflict'))
    })
  }
})

test('manual models, disabling and deleting a missing model use their own endpoints', async () => {
  let models = [providerModel({ route: route() }), providerModel({ id: 42, upstream_model: 'gone', missing_streak: 1 })]
  await providersPage({
    models: () => ({ body: { items: models } }),
    api: { 'POST /providers/31/models': () => ({ status: 201, body: {} }), 'DELETE /routes/21': () => ({ status: 204 }), 'DELETE /providers/31/models/42': () => ({ status: 204 }) },
  }, async ({ page, requests, openModels, sent, confirm }) => {
    const dialog = await openModels()
    await labelled(dialog, '手工模型名称').fill('  manual-model ')
    assert.deepEqual((await sent('POST /providers/31/models', () => dialog.getByRole('button', { name: '添加手工模型' }).click())).body, { model: 'manual-model' })
    await until(() => assert.equal(requests.filter(request => request.method === 'GET' && request.path === '/providers/31/models').length, 2))
    const disable = dialog.getByRole('button', { name: '取消启用' })
    await until(async () => assert.equal(await disable.isEnabled(), true))
    models = models.map(model => ({ ...model, route: undefined }))
    const disabled = await sent('DELETE /routes/21', async () => assert.match(await confirm(() => disable.click()), /^取消启用「upstream-alpha」？将删除 Route「route-alpha」/))
    assert.deepEqual(disabled.query, { confirm: 'true', provider_model_id: '41' })
    await until(async () => assert.equal(await dialog.getByRole('status').textContent(), '已取消启用「upstream-alpha」，关联 Route 和组内引用已移除。'))
    const remove = dialog.getByRole('button', { name: '删除缺失模型' })
    await until(async () => assert.equal(await remove.isEnabled(), true))
    models = models.slice(0, 1)
    const deleted = await sent('DELETE /providers/31/models/42', async () => assert.match(await confirm(() => remove.click()), /^删除缺失模型「gone」？/))
    assert.deepEqual(deleted.query, { confirm: 'true' })
    await until(async () => assert.equal(await dialog.locator('tbody tr').count(), 1))
    assert.equal(await page.locator('main .form-error').count(), 0)
  })
})

const STALE = '待清理模型或关联配置已变化，请刷新清理预览后重新确认。'

test('bulk cleanup deletes exactly the previewed snapshot, and a stale one needs a new preview', async () => {
  // The gateway accepts only the token of its current snapshot.
  let snapshot = 1
  const preview = () => ({
    provider_id: 0, min_missing_streak: 5, preview_token: `snapshot-${snapshot}`, model_count: 1, route_count: 1, group_count: 1, membership_count: 1,
    items: [{ id: 42, provider_id: 31, provider_name: 'provider-one', upstream_model: 'gone', missing_streak: 6, last_seen_at: '2026-12-10T00:00:00Z', route_id: 22, route_alias: 'route-gone', groups: [{ id: 51, name: 'general-chat' }] }],
  })
  await providersPage({
    api: {
      'GET /provider-model-cleanup': () => ({ body: preview() }),
      'POST /provider-model-cleanup': ({ body }) => body.preview_token === preview().preview_token ? { body: preview() } : { status: 409, body: { error: { message: STALE, type: 'invalid_request_error', code: 'cleanup_preview_stale' } } },
    },
  }, async ({ page, sent, cells, closed }) => {
    const opened = await sent('GET /provider-model-cleanup', () => page.getByRole('button', { name: '清理缺失模型' }).click())
    assert.deepEqual(opened.query, { provider_id: '0' })
    const dialog = page.getByRole('dialog', { name: '全部 Providers · 清理缺失模型' })
    await dialog.locator('tbody tr').waitFor()
    assert.deepEqual(await cells(dialog.locator('tbody tr')), [['provider-one1 个模型', 'gone', 'route-gone', 'general-chat', '6 次', '12/10 08:00']])
    const apply = dialog.getByRole('button', { name: /^确认清理/ })
    const confirmed = () => sent('POST /provider-model-cleanup', () => apply.click())
    snapshot = 2
    assert.deepEqual((await confirmed()).body, { provider_id: 0, preview_token: 'snapshot-1', confirm: true })
    await until(async () => assert.equal(await dialog.getByRole('alert').textContent(), STALE))
    assert.equal(await apply.isDisabled(), true)
    await sent('GET /provider-model-cleanup', () => dialog.getByRole('button', { name: '刷新预览' }).click())
    await until(async () => assert.equal(await apply.isEnabled(), true))
    assert.deepEqual((await confirmed()).body, { provider_id: 0, preview_token: 'snapshot-2', confirm: true })
    await closed()
    assert.match(await page.locator('main .inline-warning').textContent(), /^已清理 1 个连续缺失至少 5 次的模型、1 条 Route 和 1 个组内引用。/)
  })
})

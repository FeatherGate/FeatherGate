// Behaviour of the shipped API Keys, Model Groups and Settings pages.
import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import { after, before, test } from 'node:test'
import { group, key, list, NOW, paidRoute, route } from './admin.fixture.mjs'
import { clearedCookies, labelled, launch, sentBy, until, withConsole } from './harness.mjs'

let browser
before(async () => { browser = await launch() })
after(() => browser?.close())

async function consolePage(hash, routes, body) {
  await withConsole(browser, { hash, now: NOW, routes }, async ({ page, requests, context }) => {
    const dialog = page.getByRole('dialog')
    await body({
      page, dialog, requests, context,
      field: name => labelled(dialog, name), sent: (match, action) => sentBy(requests, match, action),
      closed: () => until(async () => assert.equal(await dialog.count(), 0)),
      confirm: async action => {
        const asked = page.waitForEvent('dialog').then(async prompt => { const text = prompt.message(); await prompt.accept(); return text })
        await action()
        return asked
      },
    })
  })
}

const model = (id, ...supported_reasoning_efforts) => ({ id, context_window: null, max_output_tokens: null, supported_reasoning_efforts, reasoning_effort_map: {}, capabilities: {} })
// The catalog of forceable levels follows the levels of each public route.
const levels = { 'route-alpha': ['none', 'medium'], 'route-beta': [] }
const levelled = (route_alias, values = {}) => route({ route_alias, supported_reasoning_efforts: levels[route_alias], reasoning_effort_map: Object.fromEntries(levels[route_alias].map(effort => [effort, effort])), ...values })
const keysPage = (items, api, body) => consolePage('#/keys', {
  'GET /keys': list(...items), 'GET /model-groups': list(group({ routes: [route({ id: 23, route_alias: 'private', public_visible: false })] })), 'GET /routes': list(levelled('route-alpha'), levelled('route-beta', { id: 22 }), route({ id: 23, route_alias: 'private', public_visible: false })),
  'GET /keys/reasoning-models': list(model('general-chat', 'low', 'high'), ...Object.entries(levels).map(([id, efforts]) => model(id, ...efforts))), ...api,
}, async t => {
  await t.page.locator('main tbody tr').first().waitFor()
  await body(t)
})
const NEW_KEY = {
  name: 'bob', enabled: true, permission_mode: 'all', allowed_models: [], reasoning_policy: { default: { mode: 'follow' } }, rpm_limit: null, daily_limit: null,
  save_content: false, content_retention_days: null,
}

test('key rows summarise permissions, limits and content logging', () => keysPage([
  key(),
  key({ id: 12, name: 'limited', enabled: false, permission_mode: 'selected', allowed_models: ['route-alpha', 'general-chat'], rpm_limit: 60, daily_limit: 1000, save_content: true, content_retention_days: 7, last_used_at: null,
    reasoning_policy: { default: { mode: 'force', effort: 'high' }, models: { 'route-alpha': { mode: 'follow' } } } }),
], {}, async ({ page }) => {
  assert.deepEqual(await page.locator('main tbody tr').evaluateAll(rows => rows.map(row => [...row.cells].map(cell => cell.textContent))), [
    ['alicesk-gw-abcdef…wxyz', '启用', '全部模型思考：跟随客户端', 'RPM 不限每日 不限', '不保存', '12/20 17:00', '编辑轮换删除'],
    ['limitedsk-gw-abcdef…wxyz', '停用', '2 个模型思考：强制 high · 1 个模型设置', 'RPM 60每日 1000', '保存 7 天', '—', '编辑轮换删除'],
  ])
}))

// The gateway leaves content_retention_days out for permanent retention.
const forever = key({ save_content: true })

test('permanent content retention is named in the list', () => keysPage([forever], {}, async ({ page }) => {
  assert.equal(await page.locator('main tbody td').nth(4).textContent(), '随日志保留')
}))

test('editing a key with permanent retention keeps it', () => keysPage([forever], { 'PATCH /keys/11': () => ({ body: forever }) }, async ({ page, dialog, field, sent }) => {
  await page.getByRole('button', { name: '编辑' }).click()
  assert.equal(await field('正文保留').inputValue(), 'forever')
  const { body } = await sent('PATCH /keys/11', () => dialog.getByRole('button', { name: '保存设置' }).click())
  assert.deepEqual([body.save_content, body.content_retention_days], [true, null])
}))

test('settings put back as they were are not unsaved changes', () => keysPage([key({ permission_mode: 'selected', allowed_models: ['route-alpha', 'general-chat'], save_content: true, content_retention_days: 14 })], {}, async ({ page, dialog, field, closed }) => {
  await page.getByRole('button', { name: '编辑' }).click()
  await field('自定义天数').fill('15')
  await page.keyboard.press('Escape')
  assert.equal(await dialog.count(), 1)
  await field('自定义天数').fill('14')
  await field('route-alpha').uncheck()
  await field('route-alpha').check()
  await field('正文保留').selectOption('90')
  await field('正文保留').selectOption('custom')
  await page.keyboard.press('Escape')
  await closed()
}))

test('what a hidden key setting still remembers is not an unsaved change', () => keysPage([key()], {}, async ({ page, dialog, field, closed }) => {
  await page.getByRole('button', { name: '编辑' }).click()
  await field('指定模型').check()
  await field('route-alpha').check()
  await page.keyboard.press('Escape')
  assert.equal(await dialog.count(), 1)
  await field('全部模型').check()
  await field('保存提示词与模型输出').check()
  await field('正文保留').selectOption('90')
  await page.keyboard.press('Escape')
  assert.equal(await dialog.count(), 1)
  await field('保存提示词与模型输出').uncheck()
  await page.keyboard.press('Escape')
  await closed()
}))

test('a created key is shown once and can be copied', () => keysPage([key()], { 'POST /keys': () => ({ status: 201, body: { key: key(), secret: 'sk-gw-abcdef-synthetic-wxyz' } }) }, async ({ page, dialog, field, sent, closed, context }) => {
  await context.grantPermissions(['clipboard-read', 'clipboard-write'])
  await page.getByRole('button', { name: '生成 API Key' }).click()
  await field('名称').fill('bob')
  assert.deepEqual((await sent('POST /keys', () => dialog.getByRole('button', { name: '生成 Key' }).click())).body, NEW_KEY)
  await until(async () => assert.equal(await dialog.locator('.secret-once code').textContent(), 'sk-gw-abcdef-synthetic-wxyz'))
  await dialog.getByRole('button', { name: '复制到剪贴板' }).click()
  await dialog.getByRole('button', { name: '已复制' }).waitFor()
  assert.equal(await page.evaluate(() => navigator.clipboard.readText()), 'sk-gw-abcdef-synthetic-wxyz')
  await dialog.getByRole('button', { name: '我已安全保存' }).click()
  await closed()
  assert.doesNotMatch(await page.locator('body').textContent(), /sk-gw-abcdef-synthetic-wxyz/)
}))

test('model permissions, reasoning levels, limits and retention are sent together', () => keysPage([key()], { 'POST /keys': () => ({ status: 201, body: { key: key(), secret: 'sk-gw-abcdef-synthetic-wxyz' } }) }, async ({ page, dialog, field, sent }) => {
  await page.getByRole('button', { name: '生成 API Key' }).click()
  await field('名称').fill('bob')
  await dialog.getByRole('radio', { name: '指定模型' }).check()
  assert.deepEqual(await dialog.locator('.selection-list--models strong').allTextContents(), ['general-chat', 'route-alpha', 'route-beta'])
  await dialog.getByRole('checkbox', { name: /^route-alpha/ }).check()
  await dialog.getByRole('checkbox', { name: /^general-chat/ }).check()
  await dialog.getByRole('button', { name: '添加模型设置' }).click()
  const picker = dialog.locator('.key-reasoning-picker')
  await picker.getByRole('checkbox', { name: /^route-alpha/ }).check()
  await picker.getByRole('button', { name: '添加选中的 1 个模型' }).click()
  // New settings follow the client; only levels that model allows are offered.
  const effort = dialog.locator('.key-reasoning-model select')
  assert.equal(await effort.inputValue(), 'follow')
  assert.deepEqual(await effort.locator('option').allTextContents(), ['不强制（跟随客户端 / Agent 输入）', 'none（关闭思考）', 'medium'])
  await effort.selectOption('medium')
  await field('每分钟请求数（RPM）').fill('60')
  await field('每日请求数').fill('1000')
  await field('保存提示词与模型输出').check()
  await field('正文保留').selectOption('custom')
  await field('自定义天数').fill('14')
  assert.deepEqual((await sent('POST /keys', () => dialog.getByRole('button', { name: '生成 Key' }).click())).body, {
    ...NEW_KEY, permission_mode: 'selected', allowed_models: ['route-alpha', 'general-chat'], reasoning_policy: { default: { mode: 'follow' }, models: { 'route-alpha': { mode: 'force', effort: 'medium' } } },
    rpm_limit: 60, daily_limit: 1000, save_content: true, content_retention_days: 14,
  })
}))

const outdated = key({ reasoning_policy: { default: { mode: 'follow' }, models: { 'route-alpha': { mode: 'force', effort: 'max' }, retired: { mode: 'force', effort: 'low' } } } })

test('a forced level the model no longer allows cannot be saved', () => keysPage([outdated], {}, async ({ page, dialog, requests }) => {
  await page.getByRole('button', { name: '编辑' }).click()
  const setting = name => dialog.locator('.key-reasoning-model').filter({ hasText: name })
  assert.equal(await setting('route-alpha').locator('option:disabled').textContent(), '原设置 max 已不被模型允许，请重新选择')
  assert.match(await setting('retired').textContent(), /当前不适用：模型不可见或已删除/)
  await dialog.getByRole('button', { name: '保存设置' }).click()
  await until(async () => assert.match(await page.locator('main .form-error').textContent(), /^模型 route-alpha 不允许强制 max/))
  assert.equal(requests.some(request => request.method === 'PATCH'), false)
}))

test('an outdated forced level can be replaced after a refused save', () => keysPage([outdated], { 'PATCH /keys/11': () => ({ body: key() }) }, async ({ page, dialog, sent }) => {
  await page.getByRole('button', { name: '编辑' }).click()
  const setting = name => dialog.locator('.key-reasoning-model').filter({ hasText: name })
  await dialog.getByRole('button', { name: '保存设置' }).click()
  await page.locator('main .form-error').waitFor()
  await setting('route-alpha').locator('select').selectOption('none', { timeout: 2000 })
  await setting('retired').getByRole('button', { name: '移除设置' }).click({ timeout: 2000 })
  const { body } = await sent('PATCH /keys/11', () => dialog.getByRole('button', { name: '保存设置' }).click())
  assert.deepEqual(body.reasoning_policy, { default: { mode: 'follow' }, models: { 'route-alpha': { mode: 'force', effort: 'none' } } })
}))

test('rotating and deleting a key ask first', () => {
  let keys = [key()]
  return keysPage(keys, {
    'GET /keys': () => ({ body: { items: keys } }),
    'POST /keys/11/rotate': () => {
      keys = [key({ revision: 'key-rotated' })]
      return { body: { key: keys[0], secret: 'sk-gw-abcdef-rotated-wxyz' } }
    },
    'DELETE /keys/11': () => { keys = []; return { status: 204 } },
  }, async ({ page, dialog, sent, confirm, closed }) => {
    const rotated = await sent('POST /keys/11/rotate', async () => assert.equal(await confirm(() => page.getByRole('button', { name: '轮换' }).click()), '轮换「alice」？旧 Key 会立即失效。'))
    assert.equal(rotated.headers['x-config-revision'], 'key-initial')
    await until(async () => assert.equal(await dialog.locator('.secret-once code').textContent(), 'sk-gw-abcdef-rotated-wxyz'))
    await page.keyboard.press('Escape') // which could be meant for something else, and would lose the secret
    assert.equal(await dialog.count(), 1)
    await dialog.getByRole('button', { name: '我已安全保存' }).click()
    await closed()
    const removed = await sent('DELETE /keys/11', async () => assert.equal(await confirm(() => page.getByRole('button', { name: '删除' }).click()), '永久删除下游 Key「alice」？'))
    assert.equal(removed.headers['x-config-revision'], 'key-rotated')
    await until(async () => assert.doesNotMatch(await page.locator('main tbody').textContent(), /alice/))
    assert.equal(await page.locator('main .form-error').count(), 0)
  })
})

// Suggested by cost: free, then paid, then unknown.
const members = [route(), paidRoute({ id: 22, route_alias: 'route-beta' }), route({ id: 23, route_alias: 'route-gamma', cost_type: 'free', available: false })]
const groupsPage = (api, body) => consolePage('#/groups', { 'GET /model-groups': list(group({ public_visible: false, routes: members })), 'GET /routes': list(...members), ...api }, async t => {
  await t.page.locator('.group-card').waitFor()
  await body({ ...t, order: () => t.page.locator('.route-order strong').allTextContents() })
})
const GROUP = { revision: 'group-initial', name: 'general-chat', enabled: true, public_visible: false }

test('fallback order is changed one step or by suggestion, and restored when saving fails', async () => {
  let fail = false
  let saved = members
  await groupsPage({
    'GET /model-groups': () => ({ body: { items: [group({ public_visible: false, routes: saved })] } }),
    'PATCH /model-groups/51': ({ body }) => {
      if (fail) return { status: 500, body: { error: 'synthetic failure' } }
      saved = body.route_ids.map(id => members.find(member => member.id === id))
      return { body: group({ public_visible: false, routes: saved }) }
    },
    'POST /model-groups/51/suggest-order': () => ({ body: { route_ids: [23, 22, 21] } }),
  }, async ({ page, requests, sent, order }) => {
    const loads = () => requests.filter(request => request.method === 'GET' && request.path === '/model-groups').length
    const patched = async action => (await sent('PATCH /model-groups/51', action)).body
    assert.deepEqual(await patched(() => page.getByRole('button', { name: '下移' }).first().click()), { ...GROUP, route_ids: [22, 21, 23] })
    await until(async () => assert.deepEqual(await order(), ['route-beta', 'route-alpha', 'route-gamma']))
    assert.equal(await page.getByRole('button', { name: '上移' }).first().isDisabled(), true)
    assert.deepEqual(await patched(() => sent('POST /model-groups/51/suggest-order', () => page.getByRole('button', { name: '按费用排序并保存' }).click())), { ...GROUP, route_ids: [23, 22, 21] })
    await until(async () => assert.deepEqual(await order(), ['route-gamma', 'route-beta', 'route-alpha']))
    fail = true
    const before = loads()
    assert.deepEqual((await patched(() => page.getByRole('button', { name: '下移' }).first().click())).route_ids, [22, 23, 21])
    await until(() => assert.ok(loads() > before))
    await until(async () => assert.deepEqual(await order(), ['route-gamma', 'route-beta', 'route-alpha'])) // as last saved
  })
})

let groups = [group({ public_visible: false, routes: members })]
test('groups are created, edited and deleted', () => groupsPage({
  'GET /model-groups': () => ({ body: { items: groups } }),
  'POST /model-groups': () => ({ status: 201, body: {} }), 'PATCH /model-groups/51': () => ({ body: {} }), 'DELETE /model-groups/51': () => { groups = []; return { status: 204 } },
}, async ({ page, dialog, field, sent, confirm, closed }) => {
  await page.getByRole('button', { name: '创建 Model Group' }).click()
  await field('公开 model ID').fill('new-group')
  await dialog.getByRole('checkbox', { name: /^route-beta/ }).check()
  await dialog.getByRole('checkbox', { name: /^route-alpha/ }).check()
  const save = dialog.getByRole('button', { name: '保存 Model Group' })
  assert.deepEqual((await sent('POST /model-groups', () => save.click())).body, { name: 'new-group', enabled: true, route_ids: [22, 21] })
  await closed()
  await page.getByRole('button', { name: '编辑' }).click()
  await dialog.getByRole('checkbox', { name: /^启用此组/ }).uncheck()
  assert.deepEqual((await sent('PATCH /model-groups/51', () => save.click())).body, { ...GROUP, enabled: false, route_ids: [21, 22, 23] })
  await closed()
  const removed = await sent('DELETE /model-groups/51', async () => assert.equal(await confirm(() => page.getByRole('button', { name: '删除' }).click()), '删除 Model Group「general-chat」？其中 Route 不会被删除。'))
  assert.equal(removed.headers['x-config-revision'], 'group-initial')
  await until(async () => assert.equal(await page.locator('.group-card').count(), 0))
  assert.equal(await page.locator('main .form-error').count(), 0)
}))

const SETTINGS = { revision: 's-1', timeouts: { connect: 8, failover_after: 90, max_duration: 0, stream_idle: 240, request_body: 100 }, retention: { metadata_days: 180 }, allow_private_upstreams: false }
const STATUS = {
  uptime_seconds: 90, version: '2026.12.25.1', git_commit: 'synthetic', memory_alloc_bytes: 52_428_800, database_bytes: 1_610_612_736, disk_total_bytes: 107_374_182_400,
  disk_free_bytes: 53_687_091_200, sqlite_status: 'ok', last_cleanup_at: '2026-12-19T20:10:00Z', last_automatic_sync_at: '2026-12-19T20:00:00Z', next_automatic_sync_at: '2026-12-20T20:00:00Z',
}
const settingsPage = (section, api, body) => consolePage('#/settings', { 'GET /settings': () => ({ body: SETTINGS }), 'GET /system/status': () => ({ body: STATUS }), ...api }, async t => {
  await t.page.getByRole('navigation', { name: '设置分类' }).getByRole('button', { name: section }).click()
  await body({ ...t, field: name => t.page.locator('.settings-content').getByLabel(new RegExp('^' + name)) })
})

test('gateway timeouts load and save under their current names, with an empty total as unlimited', () => settingsPage('网关设置', { 'PATCH /settings': () => ({ body: SETTINGS }) }, async ({ page, field, sent }) => {
  await until(async () => assert.equal(await field('连接超时').inputValue(), '8'))
  assert.deepEqual(await Promise.all(['上传超时', '切换线路前等待', '流式空闲超时', '最长总时长'].map(name => field(name).inputValue())), ['100', '90', '240', ''])
  const save = async () => (await sent('PATCH /settings', () => page.getByRole('button', { name: /^保存/ }).click())).body
  const { retention, ...gateway } = SETTINGS
  assert.deepEqual(await save(), gateway)
  assert.equal(await page.locator('.success-banner').textContent(), '设置已保存，后续请求生效，无需重启。')
  await field('最长总时长').fill('7200')
  await field('流式空闲超时').fill('120')
  await field('允许访问内网服务').check()
  assert.deepEqual(await save(), { ...gateway, timeouts: { ...SETTINGS.timeouts, max_duration: 7200, stream_idle: 120 }, allow_private_upstreams: true })
}))

test('retention can be saved and cleaned up on demand', () => settingsPage('日志保留', { 'PATCH /settings': () => ({ body: SETTINGS }), 'POST /system/cleanup': () => ({ body: { ok: true } }) }, async ({ page, field, sent }) => {
  await until(async () => assert.equal(await field('日志保留天数').inputValue(), '180'))
  await field('日志保留天数').fill('30')
  assert.deepEqual((await sent('PATCH /settings', () => page.getByRole('button', { name: /^保存/ }).click())).body, { revision: 's-1', retention: { metadata_days: 30 } })
  await sent('POST /system/cleanup', () => page.getByRole('button', { name: '立即执行清理' }).click())
  await until(async () => assert.equal(await page.locator('.success-banner').textContent(), '日志清理已完成。'))
}))

test('changing credentials validates locally, then returns to the login page', () => settingsPage('账号设置', { 'POST /auth/change-credentials': () => ({ headers: { 'Set-Cookie': clearedCookies }, body: { ok: true, username: 'renamed', must_change_password: false, all_sessions_revoked: true, message: 'credentials changed, sign in again' } }) }, async ({ page, field, sent, requests }) => {
  const save = page.getByRole('button', { name: '保存并重新登录' })
  const rejected = async message => { await save.click(); assert.equal(await page.getByRole('alert').textContent(), message) }
  await field('当前密码').fill('old-password-1')
  await rejected('请修改用户名或设置新密码。')
  await field('新密码').fill('new-password-1')
  await field('再次输入新密码').fill('new-password-2')
  await rejected('两次输入的新密码不一致。')
  assert.equal(requests.some(request => request.method === 'POST'), false)
  await field('再次输入新密码').fill('new-password-1')
  await field('用户名').fill('renamed')
  assert.deepEqual((await sent('POST /auth/change-credentials', () => save.click())).body, { current_password: 'old-password-1', new_username: 'renamed', new_password: 'new-password-1' })
  await until(async () => assert.match(await page.locator('.login-card').textContent(), /管理员账号已更新，所有会话已失效/))
  assert.equal(await page.getByRole('textbox', { name: '用户名' }).inputValue(), 'renamed')
}))

// Fields follow configDocument in internal/app/admin_misc.go.
const CONFIG = {
  version: 1, exported_at: '2026-12-19T00:00:00Z',
  providers: [{ name: 'new', protocol: 'openai', base_url: 'https://new.invalid/v1', note: '', auto_sync: true, needs_api_key: true }],
  routes: [{ provider_name: 'new', upstream_model: 'upstream-alpha', config: { provider_model_id: 0, route_alias: 'alpha', enabled: true, public_visible: true, cost_type: 'unknown', input_price_nano: null, output_price_nano: null } }],
  model_groups: [{ name: 'chat', enabled: true, public_visible: true, route_aliases: ['alpha'] }],
  api_keys: [{ name: 'alice', enabled: true, permission_mode: 'all', allowed_models: [], save_content: false }],
  settings: SETTINGS,
}

test('configuration is exported, previewed and applied with a decision per conflict', () => settingsPage('配置导入', {
  'GET /config/export': () => ({ body: CONFIG }),
  'POST /config/import/preview': () => ({ body: { revision: 'rev-1', add: ['provider:new', 'key:alice'], modify: ['route:alpha', 'group:chat'], settings_changes: [], conflicts: ['route:alpha', 'group:chat'] } }),
  'POST /config/import/apply': () => ({ body: { ok: true } }),
}, async ({ page, sent }) => {
  const [download] = await Promise.all([page.waitForEvent('download'), page.getByRole('button', { name: '下载脱敏配置' }).click()])
  assert.equal(download.suggestedFilename(), 'feathergate-config-2026-12-20.json')
  assert.deepEqual(JSON.parse(await readFile(await download.path(), 'utf8')), CONFIG)
  await page.locator('input[type=file]').setInputFiles({ name: 'config.json', mimeType: 'application/json', buffer: Buffer.from(JSON.stringify(CONFIG)) })
  assert.deepEqual((await sent('POST /config/import/preview', () => page.getByRole('button', { name: '生成差异预览' }).click())).body, CONFIG)
  const preview = page.locator('.import-preview')
  await until(async () => assert.match(await preview.locator('header').textContent(), /2 新增 · 2 修改 · 2 冲突/))
  await preview.getByRole('radio').nth(1).check()
  assert.deepEqual((await sent('POST /config/import/apply', () => preview.getByRole('button').last().click())).body, {
    revision: 'rev-1', config: CONFIG, decisions: { 'route:alpha': 'import', 'group:chat': 'current' },
  })
}))

test('system status is readable and can start a provider sync', () => settingsPage('系统状态', { 'POST /providers/sync-all': () => ({ body: { ok: true } }) }, async ({ page, sent }) => {
  const content = page.locator('.settings-content')
  await until(async () => assert.match(await content.textContent(), /2026\.12\.25\.1/))
  const text = await content.textContent()
  for (const part of ['已运行 90.0 s', '50.0 MB', '1.50 GB', '> 1 GB', '12/20 04:10', '12/20 04:00', '12/21 04:00']) assert.ok(text.includes(part), part)
  await sent('POST /providers/sync-all', () => page.getByRole('button', { name: '立即同步所有 Provider', exact: true }).click())
}))

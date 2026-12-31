// Exercise both tools through the shipped UI. withConsole rejects any write not matched by sentBy.
import assert from 'node:assert/strict'
import { after, before, test } from 'node:test'
import { attempt, key, list, NOW, route } from './admin.fixture.mjs'
import { launch, sentBy, withConsole } from './harness.mjs'
import { finished } from './playground.fixture.mjs'

let browser
before(async () => { browser = await launch() })
after(() => browser?.close())

const control = (scope, name) => scope.locator('input, select, textarea').and(scope.getByLabel(name))
const phone = { width: 390, height: 844 }

async function language(page, value) {
  await page.locator('.topbar .display-trigger').click()
  const dialog = page.getByRole('dialog')
  await dialog.locator('select[data-preference="language"]').selectOption(value)
  await dialog.getByRole('button', { name: value === 'en' ? 'Done' : '完成', exact: true }).click()
}

async function fitsPhone(page) {
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), phone.width)
}

const diagnostics = {
  version: 1, request_outcome: 'failed', error_source: 'upstream', error_stage: 'headers',
  error_code: 'upstream_http_error', upstream_request_id: 'up-123', provider_error_message: '上游拒绝 · try later',
}

test('Playground translates validation and live diagnostics without changing the draft or replaying the stream', () => withConsole(browser, {
  hash: '#/playground?route=21', now: NOW, viewport: phone, routes: {
    'GET /routes': list(route()), 'GET /model-groups': list(), 'GET /keys': list(key({ name: '测试账号' })),
    'POST /tools/playground': () => finished({
      success: false, http_status: 502, text: '', error: 'all_routes_failed', diagnostics,
      attempts: [attempt({ status: 'failed', http_status: 429, diagnostics })],
    }),
  },
}, async ({ page, requests }) => {
  const form = page.locator('.playground-form')
  const message = control(form, /用户消息|User Message/)
  const warning = form.locator('#playground-charge')
  assert.equal(await warning.isVisible(), true)
  assert.match(await warning.innerText(), /供应商.*可能产生费用/)
  assert.equal(await form.locator('button[type=submit]').getAttribute('aria-describedby'), 'playground-charge')
  const draft = '保留原文 · Send test request'
  await form.locator('select[required] option[value="21"]:checked').waitFor({ state: 'attached' })
  await control(form, '以下游 Key 身份测试').selectOption({ label: '测试账号' })
  await message.fill(draft)
  await control(form, '历史消息 JSON').fill('{}')
  await form.getByRole('button', { name: '发送测试请求' }).click()
  assert.equal(await form.getByRole('alert').textContent(), '历史消息 JSON 必须是数组')
  await language(page, 'en')
  assert.equal(await form.getByRole('alert').textContent(), 'Message history JSON must be an array')
  assert.match(await warning.innerText(), /provider.*may incur charges/)
  await control(form, 'Message history JSON').fill('[]')
  const sent = await sentBy(requests, 'POST /tools/playground', () => form.getByRole('button', { name: 'Send test request' }).click())
  assert.equal(sent.headers.accept, 'text/event-stream')
  assert.deepEqual(sent.body, {
    api: 'chat', target_type: 'route', target_id: 21, key_id: 11,
    request: { model: 'route-alpha', stream: true, stream_options: { include_usage: true },
      messages: [{ role: 'system', content: 'You are a helpful assistant.' }, { role: 'user', content: draft }] },
  })
  const output = page.locator('.playground-output')
  const details = output.locator('.playground-diagnostics')
  await details.getByText('Result diagnostics and completion details', { exact: true }).click()
  assert.equal(await details.locator('.diagnostic-reason').innerText(), 'The upstream service returned an unsuccessful HTTP status.')
  assert.equal(await details.locator('.provider-error-detail p').innerText(), diagnostics.provider_error_message)
  for (const text of ['Waiting for headers', 'Upstream service', 'upstream_http_error', 'req-play', 'up-123']) {
    assert.ok(await details.getByText(text, { exact: true }).isVisible(), text)
  }
  await fitsPhone(page)
  await language(page, 'zh-CN')
  assert.equal(await message.inputValue(), draft)
  assert.equal(await details.locator('.diagnostic-reason').innerText(), '上游返回了非成功的 HTTP 状态。')
  assert.equal(await output.locator('.response-content pre').innerText(), 'HTTP 429 · 上游拒绝 · try later')
  assert.equal(requests.filter(request => request.path === '/routes').length, 1)
}))

const model = '目录模型-v2'
const probeError = '模型不可用 · The requested model is unavailable for the selected account. Check the upstream configuration and try again.'

test('API probe keeps temporary inputs, model IDs and raw errors across language changes on mobile', () => withConsole(browser, {
  hash: '#/probe', now: NOW, viewport: phone, routes: {
    'POST /tools/probe': () => ({ body: { credentials_persisted: false, attempts: [
      { protocol: 'openai', success: false, http_status: 403, error: probeError, requested_model: model, requested_model_found: false },
    ] } }),
  },
}, async ({ page, requests }) => {
  assert.equal(await page.locator('.tool-form-panel .form-grid .setting-help').count(), 0)
  await control(page, 'Base URL').fill('https://probe.invalid/v1')
  await control(page, 'API Key').fill('synthetic-key')
  await control(page, '模型名称').fill(model)
  const hint = page.getByRole('tooltip')
  await page.getByRole('button', { name: '了解API Key', exact: true }).tap()
  await hint.waitFor()
  assert.doesNotMatch(await hint.innerText(), /synthetic-key/)
  await page.keyboard.press('Escape')
  await hint.waitFor({ state: 'hidden' })
  await language(page, 'en')
  await control(page, 'Protocol').selectOption('openai')
  const sent = await sentBy(requests, 'POST /tools/probe', () => page.getByRole('button', { name: 'Start probe' }).click())
  assert.deepEqual(sent.body, { base_url: 'https://probe.invalid/v1', api_key: 'synthetic-key', model, protocol: 'openai', preset_id: '' })
  const result = page.locator('.probe-result')
  assert.equal(await result.locator('h2').innerText(), 'Catalog probe failed')
  assert.equal(await result.locator('.inline-warning code').innerText(), model)
  assert.ok(await result.getByText(probeError, { exact: true }).isVisible())
  const save = result.getByRole('button', { name: 'Save as manual model' })
  assert.ok(await save.isVisible())
  await save.click()
  const dialog = page.getByRole('dialog')
  assert.match(await dialog.innerText(), /store this upstream key.*04:00 \(Shanghai\)/)
  await dialog.getByRole('button', { name: 'Cancel', exact: true }).click()
  await dialog.waitFor({ state: 'detached' })
  await fitsPhone(page)
  await language(page, 'zh-CN')
  assert.equal(await control(page, 'API Key').inputValue(), 'synthetic-key')
  assert.equal(await control(page, '模型名称').inputValue(), model)
  assert.equal(await result.locator('h2').innerText(), '目录探测失败')
  assert.ok(await result.getByText(probeError, { exact: true }).isVisible())
}))

const openaiNote = 'OpenAI 账单接口不属于普通 API Key 的通用模型探测接口，未在此处调用。'
const presetNote = { supported: false, success: false, note: openaiNote, note_code: 'balance_unavailable.openai' }

test('API probe translates only identified gateway account notes and keeps the original in diagnostics', async () => {
  let account = presetNote
  await withConsole(browser, {
    hash: '#/probe', now: NOW, viewport: phone, routes: {
      'POST /tools/probe': () => ({ body: { credentials_persisted: false, attempts: [
        { protocol: 'openai', success: true, http_status: 200, models: [model], account },
      ] } }),
    },
  }, async ({ page, requests }) => {
    await language(page, 'en')
    await control(page, 'URL preset').selectOption('openai')
    await control(page, 'API Key').fill('synthetic-key')
    const probe = () => sentBy(requests, 'POST /tools/probe', () => page.getByRole('button', { name: 'Start probe' }).click())
    const note = page.locator('.probe-account > p.muted')
    assert.equal((await probe()).body.preset_id, 'openai')
    assert.equal(await note.innerText(), 'OpenAI billing is outside the standard model probe for API keys. The probe skipped billing requests.')
    await fitsPhone(page)
    const debug = page.locator('.probe-result > details.debug-block')
    await debug.locator('summary').click()
    assert.deepEqual(JSON.parse(await debug.locator('pre').innerText()).attempts[0].account, {
      note: openaiNote, note_code: presetNote.note_code,
    })
    await language(page, 'zh-CN')
    assert.equal(await note.innerText(), openaiNote)
    await language(page, 'en')
    assert.equal(requests.filter(request => request.path === '/tools/probe').length, 1)

    // Neither the selected preset nor a matching string proves who wrote the note.
    for (const original of [
      { supported: false, success: false, note: openaiNote },
      { ...presetNote, note_code: 'balance_unavailable.future', note: '保留未知说明' },
      { supported: true, success: true, note: '上游原文' },
    ]) {
      account = original
      await probe()
      assert.equal(await note.innerText(), original.note)
    }

    account = { ...presetNote, note_code: 'balance_unavailable.feathergate', note: '当前网关预设没有上游账户余额接口。' }
    await control(page, 'URL preset').selectOption({ label: 'FeatherGate' })
    const warning = page.locator('.tool-form-panel [role=status]').filter({ hasText: 'server changed' })
    await warning.waitFor()
    assert.doesNotMatch(await warning.innerText(), /synthetic-key/)
    assert.equal(await control(page, 'API Key').inputValue(), 'synthetic-key')
    const url = await control(page, 'Base URL').inputValue()
    const { base_url, protocol, preset_id } = (await probe()).body
    assert.deepEqual([base_url, protocol, preset_id], [url, 'openai', 'feathergate'])
    assert.equal(await note.innerText(), 'This gateway preset has no upstream account balance endpoint.')
    await language(page, 'zh-CN')
    assert.equal(await note.innerText(), account.note)
  })
})

test('a pinned hint is dismissed with its page while the playground keeps the draft', () => withConsole(browser, {
  hash: '#/playground?route=21', now: NOW, viewport: phone, routes: {
    'GET /routes': list(route()), 'GET /model-groups': list(), 'GET /keys': list(),
  },
}, async ({ page }) => {
  const form = page.locator('.playground-form')
  const message = control(form, '用户消息')
  for (const label of ['输出模式', '用户消息', '系统提示词', 'Temperature', 'Top P', 'Max Tokens']) {
    assert.equal(await form.getByRole('button', { name: '了解' + label, exact: true }).count(), 0)
  }
  const draft = 'read help and keep editing'
  await message.fill(draft)
  const tooltip = page.getByRole('tooltip')
  await form.locator('.setting-help').first().tap()
  await tooltip.waitFor()
  await page.evaluate(() => { location.hash = '#/probe' })
  await page.locator('[name=probe_upstream_base_url]').waitFor()
  assert.equal(await tooltip.count(), 0)
  await page.evaluate(() => { location.hash = '#/playground?route=21' })
  assert.equal(await message.inputValue(), draft)
  assert.equal(await tooltip.count(), 0)
}))

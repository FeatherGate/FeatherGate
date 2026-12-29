import assert from 'node:assert/strict'
import { after, before, test } from 'node:test'
import { NOW } from './admin.fixture.mjs'
import { launch, sentBy, withConsole } from './harness.mjs'

let browser
before(async () => { browser = await launch() })
after(() => browser?.close())

const settings = {
  revision: 'current', allow_private_upstreams: true, retention: { metadata_days: 63 },
  timeouts: { connect: 8, request_body: 120, failover_after: 60, max_duration: 150, stream_idle: 300 },
}
const changes = [
  { field: 'timeouts.max_duration', current: 150, incoming: 0 },
  { field: 'retention.metadata_days', current: 63, incoming: 45 },
  { field: 'allow_private_upstreams', current: true, incoming: false },
]
const file = { version: 1, settings: { timeouts: { max_duration: 0 }, retention: { metadata_days: 45 }, allow_private_upstreams: false } }

async function scenario(reply, check, width = 1440, supplied = changes) {
  const routes = {
    'GET /settings': () => ({ body: settings }),
    'POST /config/import/preview': () => ({ body: { revision: 'snapshot', add: [], modify: [], conflicts: [], settings_changes: supplied } }),
    'POST /config/import/apply': reply,
  }
  await withConsole(browser, { hash: '#/settings', now: NOW, viewport: { width, height: 844 }, routes }, async ({ page, requests, settled }) => {
    const content = page.locator('.settings-content')
    const button = name => page.getByRole('button', { name, exact: true })
    const draft = content.getByLabel('连接超时', { exact: true })
    await draft.fill('19')
    await button('配置导入 / 导出').click()
    await page.locator('main input[type=file]').setInputFiles({ name: 'changes.json', mimeType: 'application/json', buffer: Buffer.from(JSON.stringify(file)) })
    const compare = async () => {
      await sentBy(requests, 'POST /config/import/preview', () => button('生成差异预览').click())
      await settled()
    }
    const apply = () => sentBy(requests, 'POST /config/import/apply', () => button('确认并应用').click())
    await compare()
    await check({ page, content, requests, draft, button, settled, compare, apply })
  })
}

for (const width of [1440, 390]) {
  test('settings-only import shows the effective changes before confirmation at ' + width, () => scenario(() => ({ body: { ok: true } }), async ({ page, content, apply, settled }) => {
    const preview = content.locator('.import-preview')
    assert.match(await preview.locator('header').textContent(), /3 项设置/)
    const rows = await preview.locator('li').allTextContents()
    assert.ok(rows.some(text => /最长总时长.*150 秒.*不限/.test(text)))
    assert.ok(rows.some(text => /保留.*63 天.*45 天/.test(text)))
    assert.ok(rows.some(text => /允许访问内网服务.*开启.*关闭/.test(text)))
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), true)
    assert.deepEqual((await apply()).body, { revision: 'snapshot', config: file, decisions: {} })
    await settled()
    assert.equal(await preview.count(), 0)
    // The gateway draft prevents a silent settings reload, so the old retention
    // value must be identified as stale even though the user never edited it.
    await page.getByRole('button', { name: '日志保留', exact: true }).click()
    assert.equal(await content.getByLabel('日志保留天数', { exact: true }).inputValue(), '63')
    assert.match(await content.locator('.inline-warning').textContent(), /按服务器已保存.*核对保存结果/)
    await page.getByRole('button', { name: '网关设置', exact: true }).click()
    assert.equal(await content.getByLabel('连接超时', { exact: true }).inputValue(), '19')
  }, width))
}

test('an incomplete settings preview cannot be confirmed', () => scenario(() => ({ body: { ok: true } }), async ({ content, button }) => {
  assert.equal(await button('确认并应用').count(), 0)
  assert.match(await content.getByRole('alert').innerText(), /预览不完整/)
}, 1440, [{ field: 'timeouts.connect', current: 8 }]))

for (const [name, reply] of [
  ['truncated 200', () => ({ stream: res => { res.writeHead(200, { 'Content-Type': 'application/json' }); res.end('{"ok":') } })],
  ['empty 200', () => ({ body: {} })],
  ['lost connection', () => ({ body: { ok: true } })],
  ['502', () => ({ status: 502 })],
]) {
  test('an import with ' + name + ' must be checked before trying again', () => scenario(reply, async ({ page, content, requests, draft, button, settled, compare, apply }) => {
    if (name === 'lost connection') {
      // The server completed the write, but the browser never received the response.
      await page.route('**/admin/api/config/import/apply', async route => {
        await route.fetch({ maxRetries: 0 })
        await route.abort('connectionreset')
      })
    }
    await apply()
    await settled()
    const message = await content.getByRole('alert').first().innerText()
    assert.match(message, /无法确认.*导入/)
    assert.doesNotMatch(message, /没有导入|已在单个事务中应用/)
    assert.equal(await button('确认并应用').count(), 0)
    assert.equal(requests.filter(req => req.path.endsWith('/apply')).length, 1)
    await button('网关设置').click()
    assert.equal(await draft.inputValue(), '19')
    await button('配置导入 / 导出').click()
    await compare()
    assert.equal(await button('确认并应用').count(), 1)
  }))
}

import assert from 'node:assert/strict'
import { test } from 'node:test'
import { NOW } from '../admin.fixture.mjs'
import { sentBy, until } from '../harness.mjs'
import { conflict, CUT_OFF, failure, gate, SETTINGS, withWriteConsole } from './fixture.mjs'

const settingsPage = (routes, body) => withWriteConsole({ hash: '#/settings', now: NOW, routes: { 'GET /settings': () => ({ body: SETTINGS }), ...routes } }, async ({ page, requests, settled }) => {
  const content = page.locator('.settings-content')
  await body({
    page, content, settled, requests, field: name => content.getByLabel(name, { exact: true }), sent: (match, action) => sentBy(requests, match, action), alert: () => content.getByRole('alert').textContent(),
    section: name => page.getByRole('navigation', { name: '设置分类' }).getByRole('button', { name }).click(), save: content.getByRole('button', { name: /^保存/ }),
  })
})

test('settings cannot be saved until they were read, and can be read again', async () => {
  const answers = [
    [failure, 'synthetic failure'], [{ status: 503 }, '请求失败 (503)'], [{ body: {} }, '网关返回的设置不完整。'], [{ status: 503, body: { error: { message: '' } } }, '请求失败 (503)'], ...[undefined, 1, ' '].map(revision => [{ body: { ...SETTINGS, revision } }, '网关返回的设置不完整。']),
    [{ body: '<html>', headers: { 'Content-Type': 'text/html' } }, '网关返回的设置不完整。'], [CUT_OFF, '网关的响应不完整，无法确认操作结果。请重新读取后再试。'],
  ]
  for (const [answer, message] of answers) {
    let broken = true
    await settingsPage({ 'GET /settings': () => broken ? answer : { body: SETTINGS } }, async ({ content, field, sent, alert, section, save }) => {
      for (const name of ['网关设置', '日志保留']) {
        await section(name)
        await until(async () => assert.equal(await alert(), `没有读取到当前设置，暂时不能修改：${message}`))
        assert.deepEqual([await save.count(), await content.locator('form, input').count()], [0, 0])
      }
      broken = false
      await sent('GET /settings', () => content.getByRole('button', { name: '重试' }).click())
      await until(async () => assert.equal(await field('日志保留天数').inputValue(), '180'))
    })
  }
})

test('settings are not read again while they are saved, so a form never mixes both states', () => {
  let stored = SETTINGS, lost = true
  const slow = gate()
  return settingsPage({
    'GET /settings': () => ({ body: stored }),
    'PATCH /settings': async ({ body: { revision, ...values } }) => {
      if (lost) return CUT_OFF
      await slow.passed
      stored = { ...stored, ...values, revision: 's-2' }
      return { body: stored }
    },
  }, async ({ content, field, sent, save }) => {
    await field('连接超时').fill('12')
    await sent('PATCH /settings', () => save.click())
    const again = content.getByRole('button', { name: '放弃未保存的改动并重新读取' })
    await again.waitFor()
    lost = false
    await sent('PATCH /settings', () => save.click())
    assert.equal(await again.isDisabled(), true)
    slow.open()
    await content.locator('.success-banner').waitFor()
    const { body } = await sent('PATCH /settings', () => save.click())
    assert.deepEqual([body.revision, body.timeouts.connect, await field('连接超时').inputValue()], ['s-2', 12, '12'])
  })
})

test('a save whose answer is lost claims nothing and keeps the drafts of both sections', () => settingsPage({ 'PATCH /settings': () => CUT_OFF }, async ({ content, field, sent, section, save, alert }) => {
  await field('连接超时').fill('12')
  await section('日志保留')
  await field('日志保留天数').fill('30')
  await sent('PATCH /settings', () => save.click())
  await until(async () => assert.match(await alert(), /^无法确认设置是否已保存，你的改动仍保留在下方/))
  assert.equal(await content.locator('.success-banner').count(), 0)
  assert.equal(await field('日志保留天数').inputValue(), '30')
  assert.equal(await content.locator('.inline-warning').textContent(), '立即清理按服务器已保存的保留天数执行。请先核对保存结果。')
  await section('网关设置')
  assert.equal(await field('连接超时').inputValue(), '12')
  await sent('GET /settings', () => content.getByRole('button', { name: '放弃未保存的改动并重新读取' }).click())
  await until(async () => assert.equal(await field('连接超时').inputValue(), '8'))
}))

test('a late gateway save leaves the retention draft unsaved and cleanup uses the stored days', () => {
  const slow = gate()
  let stored = SETTINGS
  return settingsPage({
    'PATCH /settings': async ({ body: { revision, ...values } }) => {
      stored = { ...stored, ...values, revision: revision === 's-1' ? 's-2' : 's-3' }
      await slow.passed
      return { body: stored }
    },
    'POST /system/cleanup': () => ({ body: { ok: true } }),
  }, async ({ content, field, sent, section, save }) => {
    const banner = content.locator('.success-banner')
    const warning = content.locator('.inline-warning')
    const days = field('日志保留天数')
    await field('连接超时').fill('12')
    await section('日志保留')
    assert.equal(await warning.count(), 0)
    await days.fill('53')
    await section('网关设置')
    const gateway = await sent('PATCH /settings', () => save.click())
    assert.deepEqual(gateway.body, { revision: 's-1', timeouts: { ...SETTINGS.timeouts, connect: 12 }, allow_private_upstreams: false })
    await section('日志保留')
    assert.equal(await save.isDisabled(), true)
    slow.open()
    await until(async () => assert.equal(await save.isEnabled(), true))
    assert.equal(await banner.count(), 0)
    assert.equal(await days.inputValue(), '53')
    assert.equal(await warning.textContent(), '立即清理按服务器已保存的保留天数执行。要使用新天数，请先保存保留策略。')
    const cleanup = await sent('POST /system/cleanup', () => content.getByRole('button', { name: '立即执行清理' }).click())
    assert.deepEqual(cleanup.body, {})
    assert.equal(stored.retention.metadata_days, 180)
    assert.equal(await banner.textContent(), '日志清理已完成。')
    assert.equal(await days.inputValue(), '53')
    assert.equal(await warning.count(), 1)
    assert.deepEqual((await sent('PATCH /settings', () => save.click())).body, { revision: 's-2', retention: { metadata_days: 53 } })
    await until(async () => assert.equal(await banner.textContent(), '日志保留策略已保存。'))
    assert.equal(await warning.count(), 0)
    await days.fill('60')
    assert.equal(await banner.count(), 0)
    assert.equal(await warning.count(), 1)
  })
})

test('cleanup warns while a submitted retention change is pending even if the draft returns to the previous value', () => {
  const pending = gate()
  return settingsPage({
    'PATCH /settings': async () => { await pending.passed; return { body: { ...SETTINGS, revision: 's-2', retention: { metadata_days: 1 } } } },
  }, async ({ content, field, section, sent, save, settled }) => {
    await section('日志保留')
    const days = field('日志保留天数')
    await days.fill('1')
    try {
      await sent('PATCH /settings', () => save.click())
      await days.fill('180')
      assert.match(await content.locator('.inline-warning').textContent({ timeout: 1500 }), /按服务器已保存.*核对保存结果/)
    } finally { pending.open() }
    await settled()
    assert.equal(await days.inputValue(), '180')
    assert.match(await content.locator('.inline-warning').textContent(), /先保存保留策略/)
    assert.equal(await content.locator('.success-banner').count(), 0)
  })
})

test('settings do not depend on the system status, whose refresh keeps a draft', () => {
  let broken = true
  return settingsPage({ 'GET /system/status': () => broken ? failure : { body: { version: 'v-read-again' } } }, async ({ page, content, field, section, alert, sent }) => {
    await until(async () => assert.equal(await field('连接超时').inputValue(), '8'))
    assert.equal(await content.getByRole('alert').count(), 0)
    await field('连接超时').fill('12')
    await section('系统状态')
    assert.equal(await alert(), 'synthetic failure')
    broken = false
    await sent('GET /system/status', () => page.getByRole('button', { name: '刷新' }).click())
    await content.getByText('v-read-again', { exact: true }).waitFor()
    assert.equal(await content.getByRole('alert').count(), 0)
    assert.doesNotMatch(await content.innerText(), /NaN/)
    broken = true
    await sent('GET /system/status', () => page.getByRole('button', { name: '刷新' }).click())
    await content.getByText('刷新失败，以下是上次读取的状态。').waitFor()
    assert.equal(await content.locator('.live-dot').count(), 0)
    assert.match(await content.innerText(), /v-read-again/)
    await section('网关设置')
    assert.equal(await field('连接超时').inputValue(), '12')
  })
})

test('each settings section saves only itself on the latest revision, and a conflict keeps the draft', () => {
  let stored = SETTINGS
  const patched = []
  return settingsPage({
    'GET /settings': () => ({ body: stored }),
    'PATCH /settings': ({ body: { revision, ...values } }) => {
      patched.push(values)
      if (revision !== stored.revision) return conflict
      stored = { ...stored, ...values, revision: `s-${Number(revision.slice(2)) + 1}` }
      return { body: stored }
    },
  }, async ({ content, field, sent, section, save, alert }) => {
    await field('连接超时').fill('12')
    await section('日志保留')
    await field('日志保留天数').fill('30')
    await sent('PATCH /settings', () => save.click())
    await content.locator('.success-banner').waitFor()
    await section('网关设置')
    assert.equal(await field('连接超时').inputValue(), '12')
    assert.equal((await sent('PATCH /settings', () => save.click())).body.revision, 's-2')
    await content.locator('.success-banner').waitFor()
    assert.deepEqual(patched, [{ retention: { metadata_days: 30 } }, { timeouts: { ...SETTINGS.timeouts, connect: 12 }, allow_private_upstreams: false }])
    stored = { ...stored, revision: 's-9', timeouts: { ...stored.timeouts, connect: 20 } }
    await field('连接超时').fill('15')
    await sent('PATCH /settings', () => save.click())
    await until(async () => assert.match(await alert(), /已被其他操作修改，没有保存/))
    assert.equal(await field('连接超时').inputValue(), '15')
    await sent('GET /settings', () => content.getByRole('button', { name: '放弃未保存的改动并重新读取' }).click())
    await until(async () => assert.equal(await field('连接超时').inputValue(), '20'))
    assert.equal(await content.getByRole('alert').count(), 0)
    assert.equal((await sent('PATCH /settings', () => save.click())).body.revision, 's-9')
  })
})

test('an import applies the very file whose differences were shown', () => {
  const slow = gate()
  let changed = true, applying = null, dRefused = true
  const difference = name => ({ body: { revision: `preview-${name}`, add: [`group:${name}`], modify: [], settings_changes: [], conflicts: [] } })
  return settingsPage({
    'POST /config/import/preview': async ({ body: { name } }) => { if (name === 'D' && dRefused) return failure; if (name === 'A') await slow.passed; return difference(name) },
    'POST /config/import/apply': async () => { await applying?.passed; return changed ? { status: 409, body: { error: { message: 'preview again', code: 'config_changed' } } } : { body: { ok: true } } },
  }, async ({ page, content, section, sent, settled, alert, field }) => {
    await until(async () => assert.equal(await field('连接超时').inputValue(), '8'))
    await field('连接超时').fill('12')
    await section('配置导入')
    const choose = name => page.locator('input[type=file]').setInputFiles({ name: `${name}.json`, mimeType: 'application/json', buffer: Buffer.from(JSON.stringify({ name })) })
    const compare = page.getByRole('button', { name: '生成差异预览' })
    const preview = page.locator('.import-preview')
    const apply = async () => (await sent('POST /config/import/apply', () => preview.getByRole('button', { name: '确认并应用' }).click())).body
    await choose('A')
    await sent('POST /config/import/preview', () => compare.click())
    await choose('B')
    slow.open()
    await settled()
    assert.equal(await preview.count(), 0)
    await sent('POST /config/import/preview', () => compare.click())
    await until(async () => assert.match(await preview.textContent(), /group · B/))
    assert.deepEqual(await apply(), { revision: 'preview-B', config: { name: 'B' }, decisions: {} })
    await until(async () => assert.match(await alert(), /^「B\.json」没有导入.*请重新生成差异预览/))
    assert.equal(await preview.count(), 0)
    // The answer about one file may arrive while the next one is reviewed.
    await sent('POST /config/import/preview', () => compare.click())
    await preview.waitFor()
    applying = gate()
    await apply()
    await choose('D')
    await sent('POST /config/import/preview', () => compare.click())
    await until(async () => assert.equal(await alert(), 'synthetic failure'))
    applying.open()
    const late = content.locator('.page-error')
    await until(async () => assert.match(await late.textContent(), /^「B\.json」没有导入/))
    assert.equal(await content.getByRole('alert').first().textContent(), 'synthetic failure') // about D
    await late.getByRole('button', { name: '知道了' }).click()
    applying = null
    dRefused = false
    await sent('POST /config/import/preview', () => compare.click())
    await until(async () => assert.match(await preview.textContent(), /group · D/))
    assert.equal(await content.getByRole('alert').count(), 0)
    changed = false
    await sent('POST /config/import/preview', () => compare.click())
    await preview.waitFor()
    await choose('C')
    assert.equal(await preview.count(), 0)
    await sent('POST /config/import/preview', () => compare.click())
    assert.deepEqual(await apply(), { revision: 'preview-C', config: { name: 'C' }, decisions: {} })
    await until(async () => assert.match(await content.locator('.success-banner').textContent(), /^「C\.json」已/))
    await section('网关设置')
    assert.equal(await field('连接超时').inputValue(), '12') // a draft outlives the import
  })
})

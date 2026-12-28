import assert from 'node:assert/strict'
import test from 'node:test'
import { nextTick, reactive } from 'vue'
import { noticeText } from '../../i18n/notice.ts'
import { MockApiError, setup } from '../../test/setup.mjs'

const stored = {
  revision: 'first', allow_private_upstreams: false, retention: { metadata_days: 90 },
  timeouts: { request_body: 100, connect: 8, failover_after: 90, max_duration: 0, stream_idle: 240 },
}

test('a pending settings save holds the shared lock and leaves newer edits in both sections intact', async () => {
  const pending = Promise.withResolvers()
  const patches = []
  const props = reactive({ section: 'gateway', username: 'admin' })
  const page = await setup('./pages/SettingsPage.vue', (_, options) => {
    if (!options) return stored
    const patch = JSON.parse(options.body)
    patches.push(patch)
    if (patches.length === 1) return pending.promise
    return { ...stored, ...patches[0], ...patch, revision: 'third' }
  }, undefined, props)
  await page.loadSettings()
  page.settings.value.connect_timeout_sec = 12
  const saving = page.saveSettings('gateway')
  page.settings.value.connect_timeout_sec = 16
  props.section = 'retention'
  await nextTick()
  page.settings.value.metadata_retention_days = 30
  await page.saveSettings('retention')
  assert.equal(patches.length, 1)
  assert.equal(patches[0].timeouts.connect, 12)
  pending.resolve({ ...stored, ...patches[0], revision: 'second' })
  await saving
  assert.equal(page.success.value, '')
  assert.equal(page.settings.value.connect_timeout_sec, 16)
  await page.saveSettings('retention')
  assert.deepEqual(patches[1], { revision: 'second', retention: { metadata_days: 30 } })
  assert.match(page.success.value, /保留策略已保存/)
  page.settings.value.metadata_retention_days = 45
  await nextTick()
  assert.equal(page.success.value, '')
})

test('a gateway save belongs to the original visit and draft, even if the user returns to the same values', async () => {
  const props = reactive({ section: 'gateway', username: 'admin' })
  let answer
  const page = await setup('./pages/SettingsPage.vue', (_, options) => options ? answer.promise : stored, undefined, props)
  await page.loadSettings()
  page.settings.value.connect_timeout_sec = 12
  const saved = { ...stored, timeouts: { ...stored.timeouts, connect: 12 } }
  const check = async (edit, response = saved) => {
    answer = Promise.withResolvers()
    const saving = page.saveSettings('gateway')
    await edit()
    answer.resolve(response)
    await saving
    assert.equal(page.success.value, '')
  }
  await check(async () => {
    props.section = 'retention'
    await nextTick()
    props.section = 'gateway'
  })
  await check(async () => {
    page.settings.value.allow_private_upstreams = true
    await nextTick()
    page.settings.value.allow_private_upstreams = false
  })
  await check(() => {}, stored) // The response does not confirm the submitted values.
  await check(() => { page.settings.value.connect_timeout_sec = 20 })
  assert.equal(page.settings.value.connect_timeout_sec, 20)
})

test('a delayed retention save and further edits leave the cleanup result visible', async () => {
  const pending = Promise.withResolvers()
  const page = await setup('./pages/SettingsPage.vue', (path, options) => {
    if (path === '/settings') return options ? pending.promise : stored
    return {}
  }, undefined, { section: 'retention', username: 'admin' })
  await page.loadSettings()
  page.settings.value.metadata_retention_days = 30
  const saving = page.saveSettings('retention')
  await page.runMaintenance('cleanup')
  pending.resolve({ ...stored, revision: 'second', retention: { metadata_days: 30 } })
  await saving
  assert.equal(page.success.value, '日志清理已完成。')
  page.settings.value.metadata_retention_days = 45
  await nextTick()
  assert.equal(page.success.value, '日志清理已完成。')
})

test('a late import success keeps the next preview, its decisions and a draft edited while waiting', async () => {
  const pending = Promise.withResolvers()
  const props = reactive({ section: 'config', username: 'admin' })
  let reads = 0
  const page = await setup('./pages/SettingsPage.vue', (path, options) => {
    if (path === '/settings') { reads++; return stored }
    if (path === '/config/import/apply') return pending.promise
    return { revision: JSON.parse(options.body).id, add: [], modify: [], conflicts: ['group:demo'], settings_changes: [] }
  }, undefined, props)
  await page.loadSettings()
  const { selectImport, previewImport, applyImport, preview, decisions } = page.transfer
  const choose = async id => {
    await selectImport({ target: { files: [{ name: id + '.json', text: async () => JSON.stringify({ id }) }] } })
    await previewImport()
  }
  await choose('first')
  const importing = applyImport()
  await choose('second')
  decisions['group:demo'] = 'incoming'
  props.section = 'gateway'
  await nextTick()
  page.settings.value.connect_timeout_sec = 18
  pending.resolve({ ok: true })
  await importing
  assert.match(page.success.value, /first\.json/)
  assert.equal(reads, 1)
  assert.equal(page.settings.value.connect_timeout_sec, 18)
  props.section = 'config'
  await nextTick()
  assert.equal(preview.value.name, 'second.json')
  assert.equal(decisions['group:demo'], 'incoming')
})

test('a configuration conflict preserves the draft and a reread discards it explicitly', async () => {
  let snapshot = stored
  const page = await setup('./pages/SettingsPage.vue', (_, options) => {
    if (options) throw new MockApiError('stale settings', 409, 'config_conflict')
    return snapshot
  }, undefined, { section: 'gateway', username: 'admin' })
  await page.loadSettings()
  page.settings.value.connect_timeout_sec = 55
  await page.saveSettings('gateway')
  assert.match(noticeText(page.errors.gateway), /设置已被其他操作修改/)
  assert.equal(page.settings.value.connect_timeout_sec, 55)
  assert.equal(page.outdated.value, true)
  assert.equal(page.saving.value, false)
  snapshot = { ...stored, revision: 'second', timeouts: { ...stored.timeouts, connect: 11 } }
  await page.loadSettings()
  assert.equal(page.settings.value.connect_timeout_sec, 11)
  assert.equal(page.outdated.value, false)
  assert.equal(page.errors.gateway, '')
})

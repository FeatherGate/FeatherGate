import assert from 'node:assert/strict'
import test from 'node:test'
import { setup } from '../../test/setup.mjs'

const old = {
  revision: 's1', allow_private_upstreams: false, retention: { metadata_days: 90 },
  timeouts: { request_body: 100, connect: 8, failover_after: 90, max_duration: 0, stream_idle: 240 },
}
const policy = { catalog_enabled: true, text_enabled: false, incident_limit: 8, daily_limit: 30 }
const view = api => setup('./pages/SettingsPage.vue', api, undefined, { section: 'gateway', username: 'operator' })

test('the paid check draft is independent of the baseline, previous saves and import refreshes', async () => {
  const calls = []
  const page = await view((_, init) => {
    if (!init) return { ...old, health_probes: policy }
    const body = JSON.parse(init.body)
    calls.push(body)
    return { ...old, health_probes: policy, ...body, revision: 's' + (calls.length + 1) }
  })
  await page.loadSettings()
  const draft = page.settings.value.health_probes
  draft.text_enabled = true
  draft.daily_limit = 3
  assert.equal(policy.text_enabled, false)
  assert.match(page.probeNotice.value, /仍关闭/)
  page.afterImport('confirmed', true)
  assert.equal(page.outdated.value, true)
  assert.equal(page.settings.value.health_probes.text_enabled, true)
  assert.match(page.probeNotice.value, /待核实/)
  await page.loadSettings()
  await page.saveSettings('retention')
  assert.equal('health_probes' in calls[0], false)
  page.settings.value.health_probes.text_enabled = true
  await page.saveSettings('gateway')
  assert.equal(calls[1].revision, 's2')
  assert.deepEqual(calls[1].health_probes, { ...policy, text_enabled: true })
  page.settings.value.health_probes.text_enabled = false
  assert.match(page.probeNotice.value, /仍开启/)
})

test('a rolling upgrade never opts into paid checks on an old draft or loses a newer edit', async () => {
  const calls = []
  const page = await view((_, options) => {
    if (!options) return old
    calls.push(JSON.parse(options.body))
    if (calls.length === 1) return { ...old, revision: 's2', health_probes: policy }
    return { ...old, revision: 's3' }
  })
  await page.loadSettings()
  await page.saveSettings('gateway')
  assert.equal('health_probes' in calls[0], false)
  assert.equal(page.settings.value.health_probes.text_enabled, false)
  page.settings.value.health_probes.text_enabled = true
  await page.saveSettings('gateway')
  assert.equal(calls[1].health_probes.text_enabled, true)
  assert.equal(page.outdated.value, true)
  assert.match(page.probeNotice.value, /待核实/)
  assert.equal(page.settings.value.health_probes.text_enabled, true)
})

test('reject nonboolean flags and malformed probe limits before any write', async () => {
  let writes = 0
  for (const override of [{ catalog_enabled: 0 }, { text_enabled: 'false' }, { daily_limit: 0 }, { daily_limit: 1.1 }, { incident_limit: 33 }, { incident_limit: null }]) {
    const page = await view((_, init) => {
      if (init) writes++
      return { ...old, health_probes: { ...policy, ...override } }
    })
    await page.loadSettings()
    assert.match(page.readError.value, /设置不完整/)
    await page.saveSettings('gateway')
  }
  assert.equal(writes, 0)
})

test('a malformed success response cannot confirm a paid policy or erase the edited draft', async () => {
  for (const invalid of [{ text_enabled: 'yes' }, { incident_limit: 0 }, { daily_limit: 1.1 }]) {
    const page = await view((_, init) => init
      ? { ...old, revision: 's2', health_probes: { ...policy, ...invalid } }
      : { ...old, health_probes: policy })
    await page.loadSettings()
    page.settings.value.health_probes.text_enabled = true
    page.settings.value.health_probes.daily_limit = 4
    await page.saveSettings('gateway')
    assert.equal(page.outdated.value, true)
    assert.match(page.probeNotice.value, /待核实/)
    assert.ok(!page.success.value)
    assert.equal(page.settings.value.health_probes.text_enabled, true)
    assert.equal(page.settings.value.health_probes.daily_limit, 4)
  }
})

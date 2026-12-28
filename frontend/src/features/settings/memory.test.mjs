import assert from 'node:assert/strict'
import test from 'node:test'
import { readFile } from 'node:fs/promises'
import { stripTypeScriptTypes } from 'node:module'
import vm from 'node:vm'
import * as vue from 'vue'
import * as latestRead from '../../useLatestRead.ts'
import { noticeText } from '../../i18n/notice.ts'
import { MockApiError, setup } from '../../test/setup.mjs'

const legacy = {
  revision: 'original', allow_private_upstreams: false, retention: { metadata_days: 90 },
  timeouts: { request_body: 100, connect: 8, failover_after: 90, max_duration: 0, stream_idle: 240 },
}
const snapshot = (limit = 0, active = 3) => ({
  memory_limit_mib: limit, limit_bytes: (limit || 256) * 2 ** 20, source: limit ? 'manual' : 'host', clamped: false,
  pressure_percent: 0.5, state: 'normal', committed_bytes: 4096, active, waiting: 0,
})
const documentFor = limit => ({ ...legacy, memory_limit_mib: limit, memory: snapshot(limit) })
const settingsPage = api => setup('./pages/SettingsPage.vue', api, undefined, { section: 'gateway', username: 'admin' })

test('legacy settings omit the new field and a malformed limit never becomes automatic', async () => {
  let response = legacy
  const writes = []
  const page = await settingsPage((path, options) => {
    assert.equal(path, '/settings')
    if (options) writes.push(JSON.parse(options.body))
    return response
  })
  await page.loadSettings()
  assert.equal(page.settings.value.memory_limit_mib, undefined)
  await page.saveSettings('gateway')
  assert.deepEqual(writes, [{ revision: legacy.revision, timeouts: legacy.timeouts, allow_private_upstreams: false }])
  for (const value of [null, '32', 31, 32.5, 1_048_577]) {
    response = { ...legacy, memory_limit_mib: value }
    await page.loadSettings()
    assert.match(page.readError.value, /设置不完整/)
    await page.saveSettings('gateway')
  }
  assert.equal(writes.length, 1)
})

test('only a gateway save can change the limit, and a blank draft submits zero', async () => {
  let stored = documentFor(0)
  const patches = []
  const page = await settingsPage((_, options) => {
    if (options) {
      const patch = JSON.parse(options.body)
      patches.push(patch)
      stored = { ...stored, ...patch, revision: String(patches.length), memory: snapshot(patch.memory_limit_mib ?? stored.memory_limit_mib) }
    }
    return stored
  })
  await page.loadSettings()
  assert.equal(page.settings.value.memory_limit_mib, '')
  for (const value of [0, 31, 32.5, 1_048_577, NaN, Infinity, '64']) {
    page.settings.value.memory_limit_mib = value
    await page.saveSettings('gateway')
    assert.match(noticeText(page.errors.gateway), /32.*MiB/)
  }
  assert.equal(patches.length, 0)
  await page.saveSettings('retention')
  assert.deepEqual(patches[0], { revision: legacy.revision, retention: legacy.retention })
  for (const value of [32, 1_048_576, '']) {
    page.settings.value.memory_limit_mib = value
    await page.saveSettings('gateway')
    assert.deepEqual(patches.at(-1), {
      revision: String(patches.length - 1), memory_limit_mib: value || 0,
      timeouts: legacy.timeouts, allow_private_upstreams: false,
    })
    assert.match(page.success.value, /已保存/)
  }
})

test('a save that first exposes a memory limit fills only this previously unavailable input', async () => {
  const patches = []
  const page = await settingsPage((_, options) => {
    if (!options) return legacy
    const patch = JSON.parse(options.body)
    patches.push(patch)
    return { ...documentFor(384), ...patch, revision: 'upgraded' }
  })
  await page.loadSettings()
  page.settings.value.connect_timeout_sec = 16
  await page.saveSettings('retention')
  assert.deepEqual(patches[0], { revision: legacy.revision, retention: legacy.retention })
  assert.match(page.success.value, /已保存/)
  assert.equal(page.settings.value.memory_limit_mib, 384)
  assert.equal(page.settings.value.connect_timeout_sec, 16)
  await page.saveSettings('gateway')
  assert.equal(patches[1].revision, 'upgraded')
  assert.equal(patches[1].memory_limit_mib, 384)
  assert.equal(patches[1].timeouts.connect, 16)
})

test('an incomplete save or conflict preserves the original revision and the newer memory draft', async () => {
  const save = Promise.withResolvers()
  const patches = []
  const page = await settingsPage((_, options) => {
    if (!options) return documentFor(64)
    patches.push(JSON.parse(options.body))
    if (patches.length === 1) return save.promise
    throw new MockApiError('changed', 409, 'config_conflict')
  })
  await page.loadSettings()
  page.settings.value.memory_limit_mib = 128
  const pending = page.saveSettings('gateway')
  page.settings.value.memory_limit_mib = 256
  save.resolve({ ...legacy, revision: 'incomplete' })
  await pending
  assert.equal(page.settings.value.memory_limit_mib, 256)
  assert.equal(page.outdated.value, true)
  assert.equal(page.success.value, '')
  assert.match(noticeText(page.errors.gateway), /无法确认/)
  await page.saveSettings('gateway')
  assert.equal(patches[1].revision, legacy.revision)
  assert.equal(patches[1].memory_limit_mib, 256)
  assert.match(noticeText(page.errors.gateway), /设置已被其他操作修改/)
  assert.equal(page.settings.value.memory_limit_mib, 256)
})

test('an accepted save refreshes the snapshot without changing edits made while it was pending', async () => {
  const save = Promise.withResolvers()
  const page = await settingsPage((_, options) => options ? save.promise : documentFor(0))
  await page.loadSettings()
  assert.equal(page.initialMemory.value.memory_limit_mib, 0)
  page.settings.value.memory_limit_mib = 96
  const pending = page.saveSettings('gateway')
  page.settings.value.memory_limit_mib = 128
  save.resolve({ ...documentFor(96), revision: 'next' })
  await pending
  assert.equal(page.initialMemory.value.memory_limit_mib, 96)
  assert.equal(page.settings.value.memory_limit_mib, 128)
  assert.equal(page.success.value, '')
})

test('a snapshot can exceed 100% pressure but cannot fabricate missing counters', async () => {
  const { readMemorySnapshot } = await memoryModule()
  assert.equal(readMemorySnapshot(snapshot()).pressure_percent, 0.5)
  assert.equal(readMemorySnapshot({ ...snapshot(), pressure_percent: 135 }).pressure_percent, 135)
  for (const invalid of [null, {}, { ...snapshot(), waiting: undefined }, { ...snapshot(), limit_bytes: 0 },
    { ...snapshot(), state: 'invalid' }, { ...snapshot(), working_bytes: -1 },
    { ...snapshot(), pressure_gc: '1' }, { ...snapshot(), single_request_bytes: -1 }, { ...snapshot(), pressure_percent: NaN }]) {
    assert.equal(readMemorySnapshot(invalid), null)
  }
})

// Unlike the page fixture, keep the real Vue lifecycle and give this module
// an isolated clock, visibility events and controllable HTTP promises.
async function memoryModule(window, document, api) {
  const context = vm.createContext({ window, document })
  const code = await readFile(new URL('./memory.ts', import.meta.url), 'utf8')
  const module = new vm.SourceTextModule(stripTypeScriptTypes(code, { mode: 'transform', disableExperimentalWarning: true }), { context })
  await module.link(name => {
    const exports = { vue, '../../api.ts': { api, ApiError: MockApiError }, '../../useLatestRead.ts': latestRead }[name]
    return new vm.SyntheticModule(Object.keys(exports), function () {
      for (const [key, value] of Object.entries(exports)) this.setExport(key, value)
    }, { context })
  })
  await module.evaluate()
  return module.namespace
}

// Mount a real Vue scope to exercise visibility and cleanup without a DOM or
// a wall-clock delay. Each timer and fetch must be advanced explicitly.
async function monitor(t, seed) {
  const initial = vue.shallowRef(seed)
  const enabled = vue.ref(true)
  const requests = []
  const timers = new Map()
  let sequence = 0
  const doc = Object.assign(new EventTarget(), { hidden: false })
  const clock = {
    setTimeout(fn, delay) { assert.equal(delay, 5000); timers.set(++sequence, fn); return sequence },
    clearTimeout(id) { timers.delete(id) },
  }
  const { useMemoryStatus } = await memoryModule(clock, doc, (path, { signal }) => {
    assert.equal(path, '/system/memory')
    const pending = Promise.withResolvers()
    requests.push({ signal, send: pending.resolve, fail: pending.reject })
    return pending.promise
  })
  let state
  const app = vue.createRenderer({ createComment: () => ({}), insert() {}, remove() {} }).createApp({
    setup() { state = useMemoryStatus(initial, () => enabled.value); return () => null },
  })
  let mounted = false
  const unmount = () => { if (mounted) app.unmount(); mounted = false }
  t.after(unmount)
  app.mount({})
  mounted = true
  const poll = () => {
    assert.equal(timers.size, 1)
    const [id, fn] = timers.entries().next().value
    timers.delete(id)
    fn()
    assert.equal(timers.size, 0)
    return requests.at(-1)
  }
  const hide = hidden => { doc.hidden = hidden; doc.dispatchEvent(new Event('visibilitychange')) }
  return { ...state, initial, enabled, requests, timers, poll, hide, unmount }
}

const settled = () => new Promise(resolve => setImmediate(resolve))

test('a settings snapshot supersedes a slow poll and failed reads preserve the last sample', async t => {
  const s = await monitor(t, snapshot())
  assert.equal(s.requests.length, 0)
  const old = s.poll()
  s.initial.value = snapshot(128)
  await vue.nextTick()
  assert.equal(old.signal.aborted, true)
  old.send(snapshot(64))
  await settled()
  assert.equal(s.memory.value.memory_limit_mib, 128)
  for (const fail of [request => request.send({}), request => request.fail(new TypeError('offline'))]) {
    fail(s.poll())
    await settled()
    assert.equal(s.memoryStale.value, true)
    assert.equal(s.memory.value.memory_limit_mib, 128)
  }
  s.refreshMemory()
  s.requests.at(-1).send(snapshot(256))
  await settled()
  assert.equal(s.memoryStale.value, false)
  assert.equal(s.memory.value.memory_limit_mib, 256)
  assert.equal(s.initial.value.memory_limit_mib, 128)
  assert.equal(s.timers.size, 1)
})

test('polls stop on hidden pages, disabled sections and unmount, even with a response pending', async t => {
  const s = await monitor(t, null)
  assert.equal(s.requests.length, 1)
  s.hide(true)
  assert.equal(s.requests[0].signal.aborted, true)
  s.requests[0].send(snapshot(64))
  await settled()
  assert.equal(s.memory.value, null)
  assert.equal(s.timers.size, 0)
  s.hide(false)
  assert.equal(s.requests.length, 2)
  s.enabled.value = false
  await vue.nextTick()
  assert.equal(s.requests[1].signal.aborted, true)
  s.refreshMemory()
  assert.equal(s.requests.length, 2)
  s.enabled.value = true
  await vue.nextTick()
  assert.equal(s.requests.length, 3)
  s.unmount()
  assert.equal(s.requests[2].signal.aborted, true)
  s.hide(false)
  s.requests[2].send(snapshot(128))
  await settled()
  assert.equal(s.memory.value, null)
  assert.equal(s.requests.length, 3)
  assert.equal(s.timers.size, 0)
})

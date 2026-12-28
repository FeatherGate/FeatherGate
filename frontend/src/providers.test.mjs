import assert from 'node:assert/strict'
import test from 'node:test'
import { setup } from './test/setup.mjs'

const providerA = { id: 1, name: 'A' }
const providerB = { id: 2, name: 'B' }
const model = { id: 11, provider_id: 1, upstream_model: 'missing-model', missing_streak: 5, route: { id: 21, route_alias: 'model-route', revision: 'route-initial' } }
const deferred = () => {
  let resolve, reject
  const promise = new Promise((yes, no) => { resolve = yes; reject = no })
  return { promise, resolve, reject }
}

const cleanup = (providerID = 0, items = [model]) => ({
  provider_id: providerID, min_missing_streak: 5, preview_token: `snapshot-${providerID}`,
  model_count: items.length, route_count: items.length, group_count: 1, membership_count: items.length,
  items: items.map(item => ({ ...item, provider_name: 'A', route_id: item.route?.id ?? null, route_alias: item.route?.route_alias ?? '', groups: [{ id: 1, name: 'Keep group' }] })),
})

async function component(api, confirm) {
  const page = await setup('./pages/ProvidersPage.vue', api, undefined, {}, false, confirm)
  return { ...page, ...page.catalog, ...page.cleanup }
}

test('editing a provider preserves its source filter in the saved payload; new providers reset it', async () => {
  const writes = []
  const page = await component(async (path, init) => {
    if (init?.method === 'PATCH') writes.push(JSON.parse(init.body))
    return { items: [] }
  })
  page.openEdit({ ...providerA, protocol: 'openai', base_url: 'https://example.invalid/v1', auto_sync: false, model_owner: 'qoder' })
  await page.save()
  assert.equal(writes[0].model_owner, 'qoder')
  assert.equal(writes[0].auto_sync, false)
  page.openCreate()
  assert.equal(page.form.model_owner, '')
})

test('batch preview makes no mutation and cancel restores provider model dialog', async () => {
  const calls = []
  const page = await component(async (path, init) => {
    calls.push({ path, init })
    return path.startsWith('/provider-model-cleanup') ? cleanup(1) : { items: [model] }
  })
  page.modelsFor.value = providerA
  await page.openCleanup(providerA)
  assert.equal(page.modelsFor.value, null)
  assert.equal(calls[0].path, '/provider-model-cleanup?provider_id=1')
  assert.equal(page.cleanupPreview.value.model_count, 1)
  await page.closeCleanup()
  assert.equal(page.cleanupOpen.value, false)
  assert.equal(page.modelsFor.value.id, 1)
  assert.equal(calls.filter(call => call.init?.method === 'POST').length, 0)
})

test('closed or superseded batch previews cannot replace the active scope', async () => {
  const first = deferred()
  const second = deferred()
  let count = 0
  const page = await component(() => ++count === 1 ? first.promise : second.promise)
  const loadingFirst = page.openCleanup(providerA)
  const loadingSecond = page.openCleanup(providerB)
  second.resolve(cleanup(2))
  await loadingSecond
  first.resolve(cleanup(1))
  await loadingFirst
  assert.equal(page.cleanupPreview.value.provider_id, 2)
  assert.equal(page.cleanupLoading.value, false)

  const pending = deferred()
  const closed = await component(() => pending.promise)
  const loading = closed.openCleanup()
  await closed.closeCleanup()
  pending.resolve(cleanup())
  await loading
  assert.equal(closed.cleanupPreview.value, null)
  assert.equal(closed.cleanupOpen.value, false)
})

test('batch submits only the reviewed scope/token once and keeps success visible if refresh fails', async () => {
  const submitted = deferred()
  const calls = []
  const page = await component(async (path, init) => {
    calls.push({ path, init })
    if (init?.method === 'POST') return submitted.promise
    if (path.startsWith('/provider-model-cleanup')) return cleanup()
    throw new Error('refresh unavailable')
  })
  page.models.value = [model, { ...model, id: 12 }]
  await page.openCleanup()
  const saving = page.confirmCleanup()
  await page.confirmCleanup()
  await page.closeCleanup()
  assert.equal(page.cleanupOpen.value, true)
  assert.equal(page.cleanupSaving.value, true)
  const mutations = calls.filter(call => call.init?.method === 'POST')
  assert.equal(mutations.length, 1)
  assert.deepEqual(JSON.parse(mutations[0].init.body), { provider_id: 0, preview_token: 'snapshot-0', confirm: true })
  submitted.resolve(cleanup())
  await saving
  assert.equal(page.cleanupOpen.value, false)
  assert.equal(page.cleanupSaving.value, false)
  assert.deepEqual(Array.from(page.models.value, item => item.id), [12])
  assert.match(page.notice.value, /已清理 1 个/)
  assert.equal(page.loadError.value, 'refresh unavailable')
})

test('rejected batch invalidates confirmation until a fresh preview is loaded', async () => {
  let posts = 0
  const page = await component(async (path, init) => {
    if (init?.method === 'POST') { posts++; throw new Error('请刷新清理预览') }
    return cleanup()
  })
  page.models.value = [model]
  await page.openCleanup()
  await page.confirmCleanup()
  await page.confirmCleanup()
  assert.equal(posts, 1)
  assert.equal(page.models.value.length, 1)
  assert.equal(page.cleanupPreview.value, null)
  assert.equal(page.cleanupError.value, '请刷新清理预览')
  await page.refreshCleanup()
  assert.equal(page.cleanupPreview.value.model_count, 1)
})

test('batch opening waits for an in-flight manual model creation to finish refreshing', async () => {
  const pending = deferred()
  const calls = []
  const page = await component(async (path, init) => {
    calls.push(path)
    if (init?.method === 'POST') return pending.promise
    if (path === '/providers/1/models') return { items: [model] }
    return { items: [] }
  })
  page.modelsFor.value = providerA
  page.manualModel.value = 'manual-fixture'
  const saving = page.addManualModel()
  await page.openCleanup(providerA)
  assert.equal(page.cleanupOpen.value, false)
  assert.equal(page.modelsFor.value.id, 1)
  pending.resolve({})
  await saving
  assert.equal(page.models.value.length, 1)
  assert.equal(page.error.value, '')
  assert.ok(calls.includes('/providers'))
  assert.ok(calls.every(path => !path.startsWith('/provider-model-cleanup')))
})

for (const scenario of ['reopened', 'retyped', 'new search', 'unchanged']) {
  test('a late manual addition clears only its own inputs: ' + scenario, async () => {
    const pending = deferred()
    const page = await component(async (path, init) => init?.method === 'POST' ? pending.promise : { items: [] })
    await page.openModels(providerA)
    page.manualModel.value = 'alpha'
    page.modelSearch.value = 'first'
    const saving = page.addManualModel()
    if (scenario === 'reopened') {
      page.modelsFor.value = null
      await page.openModels(providerA)
      page.manualModel.value = 'alpha'
      page.modelSearch.value = 'second'
    } else if (scenario === 'retyped') {
      page.manualModel.value = 'changed'
      page.manualModel.value = 'alpha'
    } else if (scenario === 'new search') {
      page.modelSearch.value = 'second'
    }
    pending.resolve({})
    await saving
    const expected = {
      reopened: ['alpha', 'second'], retyped: ['alpha', 'first'],
      'new search': ['', 'second'], unchanged: ['', ''],
    }
    assert.deepEqual([page.manualModel.value, page.modelSearch.value], expected[scenario])
  })
}

test('empty preview cannot be submitted and active single-model mutation blocks batch opening', async () => {
  let posts = 0
  const page = await component(async (path, init) => {
    if (init?.method === 'POST') posts++
    return cleanup(0, [])
  })
  page.running.set(1, `remove ${model.id}`)
  await page.openCleanup()
  assert.equal(page.cleanupOpen.value, false)
  page.running.clear()
  await page.openCleanup()
  await page.confirmCleanup()
  assert.equal(posts, 0)
})

test('failed provider switch clears old rows and rejects a stale cancellation', async () => {
  const calls = []
  const page = await component(async (path, init) => {
    calls.push({ path, init })
    if (path === '/providers/1/models') return { items: [model] }
    throw new Error('model list unavailable')
  })
  await page.openModels(providerA)
  assert.equal(page.models.value.length, 1)
  await page.openModels(providerB)
  assert.equal(page.models.value.length, 0)
  assert.equal(page.modelError.value, 'model list unavailable')
  await page.removeModel(model, false)
  assert.equal(calls.filter(call => call.init?.method === 'DELETE').length, 0)
})

test('out-of-order loads cannot replace the newest model list', async () => {
  const first = deferred()
  const second = deferred()
  let count = 0
  const page = await component(() => ++count === 1 ? first.promise : second.promise)
  const loadingFirst = page.openModels(providerA)
  const loadingSecond = page.openModels(providerA)
  second.resolve({ items: [{ ...model, route: null }] })
  await loadingSecond
  first.resolve({ items: [model] })
  await loadingFirst
  assert.equal(page.models.value[0].route, null)
  assert.equal(page.modelLoading.value, false)
})

test('dismissed confirmation makes no mutation', async () => {
  let calls = 0
  const page = await component(async () => { calls++; return { items: [] } }, () => false)
  page.modelsFor.value = providerA
  page.models.value = [model]
  await page.removeModel(model, true)
  assert.equal(calls, 0)
  assert.equal(page.models.value.length, 1)
})

test('cancel enablement supplies expected ownership and refreshes model and provider counts', async () => {
  const calls = []
  const page = await component(async (path, init) => {
    calls.push({ path, init })
    if (init?.method === 'DELETE') return null
    if (path === '/providers/1/models') return { items: [{ ...model, route: null }] }
    if (path === '/providers') return { items: [{ ...providerA, model_count: 1, route_count: 0 }] }
    return { items: [] }
  })
  page.modelsFor.value = providerA
  page.models.value = [model]
  await page.removeModel(model, false)
  assert.equal(calls[0].path, '/routes/21?confirm=true&provider_model_id=11')
  assert.equal(calls[0].init.method, 'DELETE')
  assert.equal(page.models.value[0].route, null)
  assert.equal(page.providers.value[0].route_count, 0)
  assert.match(page.modelNotice.value, /已取消启用/)
  assert.equal(page.running.size, 0)
})

test('model cancellation holds the catalog owner through refresh even when the nested route names another provider', async () => {
  const reloading = deferred()
  const started = deferred()
  const requests = []
  const page = await component(async (path, init) => {
    if (init?.method === 'DELETE') {
      requests.push({ path, revision: init.headers['X-Config-Revision'] })
      return null
    }
    if (path === '/providers/1/models') {
      started.resolve()
      return reloading.promise
    }
    return { items: [] }
  })
  page.modelsFor.value = providerA
  const row = { ...model, route: { ...model.route, provider_id: providerB.id } }
  page.models.value = [row]
  const removing = page.removeModel(row, false)
  await started.promise
  assert.deepEqual([...page.running.keys()], [providerA.id])
  assert.equal(page.models.value[0].route, null)
  await page.removeModel(row, false)
  assert.deepEqual(requests, [{ path: '/routes/21?confirm=true&provider_model_id=11', revision: 'route-initial' }])
  reloading.resolve({ items: [{ ...row, route: null }] })
  await removing
  assert.equal(page.running.size, 0)
})

test('missing model deletion is scoped and removes the row even if refresh fails', async () => {
  const calls = []
  const page = await component(async (path, init) => {
    calls.push({ path, init })
    if (init?.method === 'DELETE') return null
    if (path === '/providers/1/models') throw new Error('refresh unavailable')
    return { items: [] }
  })
  page.modelsFor.value = providerA
  page.models.value = [model]
  await page.removeModel(model, true)
  assert.equal(calls[0].path, '/providers/1/models/11?confirm=true')
  assert.equal(page.models.value.length, 0)
  assert.equal(page.modelError.value, 'refresh unavailable')
  assert.match(page.modelNotice.value, /已删除缺失模型/)
})

test('rejected deletion keeps the row and shows the error inside the modal', async () => {
  const page = await component(async () => { throw new Error('model recovered') })
  page.modelsFor.value = providerA
  page.models.value = [model]
  await page.removeModel(model, true)
  assert.equal(page.models.value.length, 1)
  assert.equal(page.modelError.value, 'model recovered')
  assert.equal(page.modelNotice.value, '')
  assert.equal(page.running.size, 0)
})

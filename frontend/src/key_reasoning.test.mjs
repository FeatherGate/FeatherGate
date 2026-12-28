import assert from 'node:assert/strict'
import test from 'node:test'
import * as keyReasoning from './reasoning.ts'
import { setup } from './test/setup.mjs'

async function component(api) {
  const page = await setup('./pages/KeysPage.vue', api)
  page.modelsRead.value = true
  return page
}

// A public model with the levels a key may force on it.
const model = (id, kind = 'route', ...efforts) => ({ id, kind, supported_reasoning_efforts: efforts.length ? efforts : ['none', 'low', 'high', 'max'] })

function mockAPI() {
  const writes = []
  const api = async (path, init) => {
    if (init?.method) {
      writes.push({ path, body: JSON.parse(init.body) })
      return { key: { id: 1 }, secret: 'synthetic-secret' }
    }
    return { items: [] }
  }
  return { api, writes }
}

test('new keys follow Agent input by default and force never offers the default sentinel', async () => {
  const { api, writes } = mockAPI()
  const page = await component(api)
  page.openCreate()
  page.form.name = 'Default'
  assert.deepEqual(JSON.parse(JSON.stringify(page.form.reasoning_policy)), { default: { mode: 'follow' }, models: {} })
  await page.save()
  assert.deepEqual(writes[0].body.reasoning_policy, { default: { mode: 'follow' } })
  assert.equal(keyReasoning.forcedReasoningEfforts.includes('default'), false)
  assert.deepEqual(keyReasoning.forcedReasoningEfforts, ['none', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max', 'adaptive'])
})

test('multiple allowed models are added together and saved with individual fixed efforts', async () => {
  const { api, writes } = mockAPI()
  const page = await component(api)
  page.openCreate()
  page.models.value = [model('public-alias'), model('public-group', 'group')]
  page.openAddModels()
  page.selectedReasoningModels.value = ['public-alias', 'public-group']
  page.addModelSettings()
  assert.equal(page.addingModels.value, false)
  assert.equal(page.policyModels.value.length, 2)
  assert.equal(page.form.reasoning_policy.models['public-alias'].mode, 'follow')
  page.setModelEffort('public-alias', 'high')
  page.setModelEffort('public-group', 'none')
  await page.save()
  assert.deepEqual(writes[0].body.reasoning_policy, { default: { mode: 'follow' }, models: { 'public-alias': { mode: 'force', effort: 'high' }, 'public-group': { mode: 'force', effort: 'none' } } })
  assert.deepEqual(writes[0].body.allowed_models, [])
})

test('selected permissions only add public allowed models and already configured models stay out of candidates', async () => {
  const { api, writes } = mockAPI()
  const page = await component(api)
  page.openCreate()
  page.models.value = [model('allowed'), model('denied'), model('configured', 'group')]
  page.form.permission_mode = 'selected'
  page.form.allowed_models = ['allowed', 'configured', 'hidden']
  page.form.reasoning_policy.models.configured = { mode: 'force', effort: 'low' }
  assert.deepEqual(Array.from(page.candidateModels.value, model => model.id), ['allowed'])
  page.selectedReasoningModels.value = ['allowed', 'denied', 'hidden', 'configured']
  page.addModelSettings()
  await page.save()
  assert.deepEqual(writes[0].body.reasoning_policy.models, { configured: { mode: 'force', effort: 'low' }, allowed: { mode: 'follow' } })
  assert.deepEqual(writes[0].body.allowed_models, ['allowed', 'configured', 'hidden'])
})

test('candidate and configured searches are independent and multi-selection survives searching', async () => {
  const { api } = mockAPI()
  const page = await component(api)
  page.openCreate()
  page.models.value = [model('Gemini-Pro'), model('Claude-Group', 'group'), model('Kimi')]
  page.openAddModels()
  page.candidateSearch.value = ' gemini '
  assert.deepEqual(Array.from(page.candidateModels.value, model => model.id), ['Gemini-Pro'])
  page.selectedReasoningModels.value = ['Gemini-Pro']
  page.candidateSearch.value = 'CLAUDE'
  page.selectedReasoningModels.value.push('Claude-Group')
  assert.deepEqual(Array.from(page.candidateModels.value, model => model.id), ['Claude-Group'])
  page.addModelSettings()
  page.configuredSearch.value = ' claude '
  assert.deepEqual(Array.from(page.configuredModels.value, model => model.id), ['Claude-Group'])
  page.openAddModels()
  assert.equal(page.candidateSearch.value, '')
  assert.deepEqual(Array.from(page.candidateModels.value, model => model.id), ['Kimi'])
  assert.deepEqual(Array.from(page.configuredModels.value, model => model.id), ['Claude-Group'])
  page.configuredSearch.value = 'no-match'
  assert.equal(page.configuredModels.value.length, 0)
  assert.equal(page.policyModels.value.length, 2)
})

test('permission changes preserve configured models, mark inactive ones, and reject stale unauthorized selections', async () => {
  const { api, writes } = mockAPI()
  const page = await component(api)
  page.openCreate()
  page.models.value = [model('first'), model('second'), model('third')]
  page.selectedReasoningModels.value = ['first', 'second']
  page.addModelSettings()
  page.openAddModels()
  page.selectedReasoningModels.value = ['third']
  page.form.permission_mode = 'selected'
  page.form.allowed_models = ['first']
  assert.equal(page.policyModels.value.find(model => model.id === 'second').applicable, false)
  assert.match(page.policyModels.value.find(model => model.id === 'second').unavailableReason, /未获准/)
  page.addModelSettings()
  assert.equal(page.hasModelReasoning('third'), false)
  page.form.permission_mode = 'all'
  assert.equal(page.policyModels.value.find(model => model.id === 'second').applicable, true)
  page.form.permission_mode = 'selected'
  await page.save()
  assert.deepEqual(Object.keys(writes[0].body.reasoning_policy.models), ['first', 'second'])
})

test('restoring follow invalidates cached candidate lists so the model can be added again', async () => {
  const { api } = mockAPI()
  const page = await component(api)
  page.openCreate()
  page.models.value = [model('__proto__'), model('other')]
  page.selectedReasoningModels.value = ['__proto__']
  page.addModelSettings()
  // Read both computed lists before removal to exercise their cached state.
  assert.deepEqual(Array.from(page.unconfiguredModels.value, model => model.id), ['other'])
  assert.deepEqual(Array.from(page.candidateModels.value, model => model.id), ['other'])
  page.removeModelSetting('__proto__')
  assert.deepEqual(Array.from(page.unconfiguredModels.value, model => model.id), ['__proto__', 'other'])
  assert.deepEqual(Array.from(page.candidateModels.value, model => model.id), ['__proto__', 'other'])
  page.selectedReasoningModels.value = ['__proto__']
  page.addModelSettings()
  assert.equal(page.hasModelReasoning('__proto__'), true)
  assert.equal(page.form.reasoning_policy.models.__proto__.mode, 'follow')
})

test('settings of hidden models are copied, block saving while forced, and can be removed', async () => {
  const key = { id: 7, name: 'Existing', permission_mode: 'selected', allowed_models: ['visible'], reasoning_policy: { default: { mode: 'follow' }, models: { hidden: { mode: 'force', effort: 'xhigh' }, deleted: { mode: 'follow' } } } }
  const { api, writes } = mockAPI()
  const page = await component(api)
  page.models.value = [model('visible')]
  page.openEdit(key)
  page.setModelEffort('hidden', 'max')
  assert.equal(page.form.reasoning_policy.models.hidden.effort, 'xhigh')
  assert.match(page.policyModels.value.find(model => model.id === 'hidden').unavailableReason, /不可见或已删除/)
  await page.save()
  assert.equal(writes.length, 0)
  assert.equal(page.editing.value.error, '模型 hidden 不允许强制 xhigh；请选择允许的档位或恢复跟随。')
  page.removeModelSetting('hidden')
  await page.save()
  assert.deepEqual(writes[0].body.reasoning_policy.models, { deleted: { mode: 'follow' } })
  assert.equal(key.reasoning_policy.models.hidden.effort, 'xhigh')
  page.openCreate()
  assert.deepEqual(Object.keys(page.form.reasoning_policy.models), [])
  assert.equal(page.configuredSearch.value, '')
})

test('a forced default must be allowed by every model that inherits it', async () => {
  const { api, writes } = mockAPI()
  const page = await component(api)
  page.models.value = [model('wide'), model('narrow', 'route', 'low')]
  page.openCreate()
  page.form.reasoning_policy.default = { mode: 'force', effort: 'max' }
  await page.save()
  assert.match(page.editing.value.error, /不适用于当前模型范围/)
  page.form.permission_mode = 'selected'
  await page.save()
  assert.equal(writes.length, 0)
  page.form.allowed_models = ['wide']
  await page.save()
  assert.deepEqual(writes[0].body.reasoning_policy, { default: { mode: 'force', effort: 'max' } })
})

test('legacy keys with absent/null policy edit and save as follow', async () => {
  for (const policy of [undefined, null]) {
    const { api, writes } = mockAPI()
    const page = await component(api)
    page.openEdit({ id: 4, name: 'Legacy', permission_mode: 'all', reasoning_policy: policy })
    await page.save()
    assert.deepEqual(writes[0].body.reasoning_policy, { default: { mode: 'follow' } })
  }
})

test('existing default force and per-model follow are preserved until explicitly changed', async () => {
  const key = { id: 9, name: 'Compatibility', permission_mode: 'all', reasoning_policy: { default: { mode: 'force', effort: 'max' }, models: { preserved: { mode: 'follow' }, fixed: { mode: 'force', effort: 'low' } } } }
  const { api, writes } = mockAPI()
  const page = await component(api)
  page.models.value = [model('preserved'), model('fixed'), model('other')]
  page.openEdit(key)
  await page.save()
  assert.deepEqual(writes[0].body.reasoning_policy, key.reasoning_policy)
  page.openEdit(key)
  page.setModelEffort('fixed', 'follow')
  assert.equal(page.form.reasoning_policy.models.fixed.mode, 'follow')
  page.restoreDefaultFollow()
  await page.save()
  assert.deepEqual(writes[1].body.reasoning_policy, { default: { mode: 'follow' }, models: { preserved: { mode: 'follow' }, fixed: { mode: 'follow' } } })
  assert.equal(key.reasoning_policy.default.mode, 'force')
  assert.equal(key.reasoning_policy.models.fixed.effort, 'low')
  assert.doesNotMatch(keyReasoning.reasoningPolicySummary(key.reasoning_policy), /例外/)
})

test('force policy rejects missing/invalid efforts before sending and switching to follow drops stale effort', async () => {
  const { api, writes } = mockAPI()
  const page = await component(api)
  page.openCreate()
  page.form.reasoning_policy.default = { mode: 'force', effort: 'default' }
  await page.save()
  assert.equal(writes.length, 0)
  assert.match(page.editing.value.error, /有效的强制思考强度/)
  keyReasoning.setReasoningMode(page.form.reasoning_policy.default, 'follow')
  await page.save()
  assert.deepEqual(writes[0].body.reasoning_policy, { default: { mode: 'follow' } })
})

test('model names that match Object properties still have explicit, removable overrides', async () => {
  const { api, writes } = mockAPI()
  const page = await component(api)
  page.openCreate()
  page.models.value = [model('__proto__'), model('constructor', 'group')]
  assert.equal(page.hasModelReasoning('constructor'), false)
  page.selectedReasoningModels.value = ['__proto__', 'constructor']
  page.addModelSettings()
  assert.equal(page.hasModelReasoning('__proto__'), true)
  page.setModelEffort('__proto__', 'max')
  page.removeModelSetting('constructor')
  await page.save()
  assert.deepEqual(Object.keys(writes[0].body.reasoning_policy.models), ['__proto__'])
  assert.equal(writes[0].body.reasoning_policy.models.__proto__.effort, 'max')
})

// The language switch must update records already on screen without reloading them.
// Keep the same wire format as the Chinese routing and access cases.
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { group, health, key, list, NOW, provider, providerModel, route } from './admin.fixture.mjs'
import { labelled, sentBy } from './harness.mjs'
import { withWriteConsole } from './writes/fixture.mjs'

const button = (scope, name) => scope.getByRole('button', { name, exact: true })
const visible = (scope, text) => scope.getByText(text, { exact: true }).waitFor()

async function switchToEnglish({ page, requests, settled }, before, after) {
  const records = page.locator('main tbody, .group-grid')
  await visible(records, before)
  await settled()
  const reads = requests.length
  await page.locator('.display-trigger').click()
  const panel = page.locator('.modal-panel')
  await panel.locator('select[data-preference="language"]').selectOption('en')
  await button(panel, 'Done').click()
  await panel.waitFor({ state: 'detached' })
  await visible(records, after)
  await settled()
  assert.equal(requests.length, reads)
  assert.equal(await page.locator('html').getAttribute('lang'), 'en')
}

// Exempt only the exact synthetic names and notes. Also check tooltips, accessible
// names and placeholders, which do not appear in the rendered text.
async function checkEnglish(page, ...data) {
  const labels = await page.evaluate(() => [
    document.body.innerText,
    ...Array.from(document.querySelectorAll('[role=tooltip]'), node => node.textContent),
    ...Array.from(document.querySelectorAll('[title], [aria-label], [placeholder], option'), node =>
      [node.title, node.getAttribute('aria-label'), node.getAttribute('placeholder'), node.tagName === 'OPTION' ? node.textContent : ''].join(' ')),
  ])
  const remaining = data.reduce((text, name) => text.replaceAll(name, ''), labels.join('\n'))
  assert.deepEqual(remaining.split('\n').filter(line => /\p{Script=Han}/u.test(line)), [])
}

const inherited = {
  provider_model_id: 41, enabled: true, cost_type: 'unknown', input_price_nano: null, output_price_nano: null, pricing: {},
  capability_overrides: route().capability_overrides, context_window_tokens: null, max_output_tokens: null,
  supported_reasoning_efforts: null, reasoning_effort_map: null, connect_timeout_sec: null, first_token_timeout_sec: null, total_timeout_sec: null,
}

test('English provider settings and model discovery preserve user names, metadata and route defaults', async () => {
  const name = '北区-同步'
  const model = providerModel({ upstream_model: '模型-alpha' })
  let upstream = provider({ name, model_count: 1, route_count: 0 })
  let created
  await withWriteConsole({ hash: '#/providers', now: NOW, routes: {
    'GET /providers': () => list(upstream)(),
    'GET /routes': () => list(...(created ? [created] : []))(),
    'PATCH /providers/31': ({ body }) => {
      upstream = { ...upstream, ...body, revision: 'provider-edited' }
      return { body: upstream }
    },
    'GET /providers/31/models': () => list({ ...model, route: created })(),
    'POST /providers/31/models/41/refresh-metadata': () => ({ body: model }),
    'POST /routes': () => {
      created = route({ provider_name: name, upstream_model: model.upstream_model, public_visible: false })
      return { status: 201, body: created }
    },
  } }, async t => {
    const { page, requests } = t
    await switchToEnglish(t, '就绪', 'Ready')
    await visible(page, name)
    await button(page, 'Edit').click()
    const edit = page.getByRole('dialog', { name: 'Edit provider' })
    assert.equal(await labelled(edit, 'Name').inputValue(), name)
    assert.equal(await labelled(edit, 'Notes').inputValue(), upstream.note)
    await labelled(edit, 'Sync models daily').uncheck()
    await checkEnglish(page, name, upstream.note)
    const patch = await sentBy(requests, 'PATCH /providers/31', () => button(edit, 'Save changes').click())
    assert.deepEqual(patch.body, {
      revision: 'provider-initial', name, protocol: 'openai', base_url: 'https://one.invalid/v1', note: '主线路', auto_sync: false, model_owner: '',
    })
    await edit.waitFor({ state: 'detached' })
    await button(page, 'Models').click()
    const catalog = page.getByRole('dialog', { name: name + ' · Discovered models' })
    await visible(catalog, model.upstream_model)
    const search = catalog.getByRole('searchbox', { name: 'Search upstream model names' })
    await search.fill('beta')
    await visible(catalog, 'No model names contain “beta”.')
    await search.fill('alpha')
    await visible(catalog, 'Matches: 1 / 1')
    await checkEnglish(page, name, upstream.note, model.upstream_model)
    const probe = await sentBy(requests, 'POST /providers/31/models/41/refresh-metadata', () => button(catalog, 'Enable').click())
    assert.deepEqual(probe.body, {})
    const enable = page.getByRole('dialog', { name: 'Enable model · ' + model.upstream_model })
    const alias = labelled(enable, 'Downstream model ID')
    assert.equal(await alias.inputValue(), model.upstream_model)
    await alias.fill('route-alpha')
    await checkEnglish(page, name, upstream.note, model.upstream_model)
    const post = await sentBy(requests, 'POST /routes', () => button(enable, 'Create route').click())
    assert.deepEqual(post.body, { ...inherited, route_alias: 'route-alpha', public_visible: false })
    await button(catalog, 'Disable').waitFor()
    await visible(catalog, 'route-alpha')
  })
})

test('English route health, capability labels and paid pricing preserve the route PATCH contract', async () => {
  let item = route()
  await withWriteConsole({ hash: '#/routes', now: NOW, routes: {
    'GET /routes': () => list(item)(),
    'GET /route-health': () => ({ body: { items: [health()], alerts: [] } }),
    'PATCH /routes/21': ({ body }) => {
      item = { ...item, ...body, revision: 'route-edited' }
      return { body: item }
    },
  } }, async t => {
    const { page, requests } = t
    await switchToEnglish(t, '目录 · 可用 · 调用正常', 'Catalog · Available · Healthy')
    assert.equal(await page.locator('.gw-cap').first().getAttribute('title'), 'Text chat: Supported')
    await checkEnglish(page)
    await button(page, 'Edit').click()
    const edit = page.getByRole('dialog', { name: 'Edit route · route-alpha' })
    await labelled(edit, 'Route alias').fill('route-new')
    await labelled(edit, 'Cost type').selectOption('paid')
    await labelled(edit, 'Input / 1M').fill('1.25')
    await labelled(edit, 'Output / 1M').fill('5')
    await labelled(edit, 'Text chat').selectOption('unsupported')
    await checkEnglish(page)
    const patch = await sentBy(requests, 'PATCH /routes/21', () => button(edit, 'Save route').click())
    assert.deepEqual(patch.body, {
      ...inherited, revision: 'route-initial', route_alias: 'route-new', public_visible: true,
      cost_type: 'paid', input_price_nano: 1_250_000_000, output_price_nano: 5_000_000_000,
      capability_overrides: { ...inherited.capability_overrides, chat: 'unsupported', input_text: 'unsupported', output_text: 'unsupported' },
    })
    await visible(page, 'route-new')
    await visible(page, '$1.25 / $5')
  })
})

test('English model groups keep route order, visibility and revisions through reorder and edit', async () => {
  const first = route()
  const second = route({ id: 22, route_alias: 'route-beta' })
  const name = '聊天-备用'
  let item = group({ name, public_visible: false, routes: [first, second] })
  await withWriteConsole({ hash: '#/groups', now: NOW, routes: {
    'GET /routes': list(first, second),
    'GET /model-groups': () => list(item)(),
    'PATCH /model-groups/51': ({ body }) => {
      item = group({ name: body.name, enabled: body.enabled, public_visible: body.public_visible, revision: item.revision + '-next',
        routes: body.route_ids.map(id => [first, second].find(member => member.id === id)) })
      return { body: item }
    },
  } }, async t => {
    const { page, requests, settled } = t
    await switchToEnglish(t, '启用', 'Enabled')
    await visible(page, name)
    await checkEnglish(page, name)
    const move = await sentBy(requests, 'PATCH /model-groups/51', () => button(page, 'Move up').last().click())
    assert.deepEqual(move.body, { revision: 'group-initial', name, enabled: true, public_visible: false, route_ids: [22, 21] })
    await settled()
    assert.deepEqual(await page.locator('.route-order strong').allTextContents(), ['route-beta', 'route-alpha'])
    await button(page, 'Edit').click()
    const edit = page.getByRole('dialog', { name: 'Edit ' + name })
    assert.equal(await labelled(edit, 'Public model ID').inputValue(), name)
    await labelled(edit, 'Enable this group').uncheck()
    await checkEnglish(page, name)
    const patch = await sentBy(requests, 'PATCH /model-groups/51', () => button(edit, 'Save model group').click())
    assert.deepEqual(patch.body, { revision: 'group-initial-next', name, enabled: false, public_visible: false, route_ids: [22, 21] })
    await visible(page, 'Disabled')
  })
})

async function checkPhoneWidth(page) {
  const overflow = await page.evaluate(() => {
    const nodes = document.querySelectorAll('html, .topbar, .modal-panel, .modal-body, .modal-footer')
    return [...nodes].filter(node => node.scrollWidth > node.clientWidth + 1)
      .map(node => [node.className || node.tagName, node.clientWidth, node.scrollWidth])
  })
  assert.deepEqual(overflow, [])
}

test('English key settings fit a phone and rotation uses the revision returned by the edit', async () => {
  const name = '客户端-启用'
  let item = key({ name })
  await withWriteConsole({ hash: '#/keys', now: NOW, viewport: { width: 390, height: 844 }, routes: {
    'GET /keys': () => list(item)(),
    'GET /model-groups': list(), 'GET /routes': list(route()),
    'GET /keys/reasoning-models': list({ id: 'route-alpha', supported_reasoning_efforts: ['low', 'high'], capabilities: {} }),
    'PATCH /keys/11': ({ body }) => {
      item = { ...item, ...body, revision: 'key-edited' }
      return { body: item }
    },
    'POST /keys/11/rotate': () => {
      item = { ...item, revision: 'key-rotated', last4: 'abcd' }
      return { body: { key: item, secret: 'sk-gw-abcdef-rotated-abcd' } }
    },
  } }, async t => {
    const { page, requests, settled } = t
    await switchToEnglish(t, '思考：跟随客户端', 'Reasoning: Follow client')
    await visible(page, name)
    await checkEnglish(page, name)
    await checkPhoneWidth(page)
    await button(page, 'Edit').click()
    const edit = page.getByRole('dialog', { name: 'Edit ' + name })
    await edit.getByRole('radio', { name: 'Selected Models' }).check()
    await edit.getByRole('checkbox', { name: /route-alpha/ }).check()
    await labelled(edit, 'Daily requests').fill('42')
    await labelled(edit, 'Save prompts and model output').check()
    await labelled(edit, 'Keep content for').selectOption('7')
    await checkEnglish(page, name)
    await checkPhoneWidth(page)
    const patch = await sentBy(requests, 'PATCH /keys/11', () => button(edit, 'Save settings').click())
    assert.deepEqual(patch.body, {
      revision: 'key-initial', name, enabled: true, permission_mode: 'selected', allowed_models: ['route-alpha'],
      reasoning_policy: { default: { mode: 'follow' } }, rpm_limit: null, daily_limit: 42, save_content: true, content_retention_days: 7,
    })
    await settled()
    await visible(page, 'Keep for 7 days')
    const prompt = page.waitForEvent('dialog').then(async dialog => {
      const message = dialog.message()
      await dialog.accept()
      return message
    })
    const rotation = await sentBy(requests, 'POST /keys/11/rotate', () => button(page, 'Rotate').click())
    assert.equal(await prompt, 'Rotate “' + name + '”? The old key will stop working immediately.')
    assert.deepEqual(rotation.body, {})
    assert.equal(rotation.headers['x-config-revision'], 'key-edited')
    const secret = page.getByRole('dialog', { name: 'Rotated · ' + name })
    await visible(secret, 'This key is shown only once.')
    await checkPhoneWidth(page)
    await button(secret, 'I’ve saved the key').click()
    await secret.waitFor({ state: 'detached' })
  })
})

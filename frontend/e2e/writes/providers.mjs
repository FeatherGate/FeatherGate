import assert from 'node:assert/strict'
import { test } from 'node:test'
import { list, NOW, provider, providerModel, route } from '../admin.fixture.mjs'
import { labelled, sentBy, until } from '../harness.mjs'
import { failure, gate, recordPage, withWriteConsole } from './fixture.mjs'

test('a refused change to its models does not hide what was found for a created provider', () => {
  const missing = providerModel({ id: 43, provider_id: 99, upstream_model: 'gamma' })
  return recordPage('Provider', async ({ dialog, server, row, sent, add, submitNew, cancel, visit, settled }) => {
    const { answers } = Object.assign(server, { answers: gate() })
    const count = values => { server.rows = server.rows.map(item => item.id === 99 ? { ...item, ...values } : item) }
    await add('created')
    await submitNew()
    count({ model_count: 0, route_count: 0 })
    await cancel()
    await visit('#/probe')
    await visit()
    await row('created').getByText('0 / 0').waitFor()
    await row('created').getByRole('button', { name: '模型' }).click()
    await labelled(dialog, '手工模型名称').fill('too long')
    await sent('POST /providers/99/models', () => dialog.getByRole('button', { name: '添加手工模型' }).click())
    await labelled(dialog, '手工模型名称').fill('')
    await dialog.getByRole('button', { name: '关闭' }).first().click()
    count({ model_count: 1 })
    server.readFails = true
    answers.open()
    await row('created').getByText('1 / 0').waitFor()
    await settled()
  }, { 'GET /providers/99/models': list(missing), 'POST /providers/99/models': () => ({ status: 400, body: { error: 'synthetic refusal' } }) })
})

test('a late answer to an edit does not hide that a sync failed meanwhile', async () => {
  for (const renamed of [false, true]) {
    await recordPage('Provider', async ({ page, server, row, edit, submit, cancel, nameField, ids: [id, other], pageError, settled }) => {
      const { answers } = Object.assign(server, { answers: gate() })
      const before = server.rows.find(item => item.id === id)
      await edit('one').click()
      if (renamed) await nameField.fill('renamed')
      await submit(id)
      await cancel()
      server.answers = null
      if (!renamed) server.rows = server.rows.map(item => item.id === id ? before : item) // saved as it was
      const saved = server.rows
      server.rows = saved.map(item => item.id === id ? { ...item, last_sync_at: '2026-12-20T10:00:00Z', last_sync_error: 'synthetic outage' } : item)
      await edit('two').click()
      await nameField.fill('moved')
      await submit(other)
      const name = renamed ? 'renamed' : 'one'
      await row(name).getByText('synthetic outage').waitFor()
      server.readFails = true
      answers.open()
      await until(async () => assert.equal(await pageError.textContent(), '已保存，但列表刷新失败：synthetic failure'))
      await settled()
      assert.equal(await row(name).getByText('synthetic outage').count(), 1)
      assert.equal(await page.locator('.summary-strip').getByText('同步失败').count(), 1)
    })
  }
})

test('the models found for a created provider are counted even if it was edited meanwhile', () => recordPage('Provider', async ({ server, row, sent, edit, add, submitNew, submit, cancel, closed, nameField, visit, settled }) => {
  const { answers } = Object.assign(server, { answers: gate() })
  await add('created')
  await submitNew()
  server.answers = null
  const count = values => { server.rows = server.rows.map(item => item.id === 99 ? { ...item, ...values } : item) }
  count({ model_count: 0, route_count: 0 })
  await cancel()
  await visit('#/probe')
  await visit()
  await edit('created').click()
  await nameField.fill('renamed')
  await sent('GET /providers', () => submit(99)) // counts nothing yet
  await closed()
  await row('renamed').getByText('0 / 0').waitFor()
  count({ model_count: 2 })
  server.readFails = true
  answers.open()
  await row('renamed').getByText('2 / 0').waitFor()
  await settled()
}))

test('a saved provider is listed though it was synced meanwhile', () => recordPage('Provider', async ({ server, row, edit, submit, cancel, nameField, ids: [id], sent, pageError, settled }) => {
  const { answers } = Object.assign(server, { answers: gate() })
  await edit('one').click()
  await nameField.fill('renamed')
  await submit(id)
  await cancel()
  server.readFails = true
  await sent('POST /providers/31/sync', () => row('one').getByRole('button', { name: '同步' }).click())
  await pageError.getByText('synthetic failure').waitFor()
  answers.open()
  await row('renamed').waitFor()
  await settled()
  assert.equal(await edit('renamed').isDisabled(), false)
}, { 'POST /providers/31/sync': () => ({ body: {} }) }))

test('a created provider does not get back a route that was deleted on another page', async () => {
  for (const late of [false, true]) {
    const erased = gate()
    let routes = [route({ id: 77, provider_id: 99, route_alias: 'old-route' })]
    await recordPage('Provider', async ({ page, server, row, sent, add, submitNew, cancel, visit, pageError, settled }) => {
      const { answers } = Object.assign(server, { answers: gate() })
      const count = values => { server.rows = server.rows.map(item => item.id === 99 ? { ...item, ...values } : item) }
      await add('created')
      await submitNew()
      count({ model_count: 1, route_count: 1 })
      server.created = server.rows.find(item => item.id === 99) // answers with what it read then
      await cancel()
      await visit('#/routes')
      page.once('dialog', prompt => prompt.accept())
      await sent('DELETE /routes/77', () => row('old-route').getByRole('button', { name: '删除' }).click())
      if (!late) {
        erased.open()
        await until(async () => assert.equal(await row('old-route').count(), 0))
      }
      count({ route_count: 0 })
      await visit()
      await row('created').getByText('1 / 0').waitFor()
      server.readFails = true
      answers.open()
      await until(async () => assert.equal(await pageError.textContent(), '已保存，但列表刷新失败：synthetic failure'))
      assert.equal(await row('created').getByText('1 / 0').count(), 1)
      erased.open()
      await settled()
      assert.equal(await row('created').getByText('1 / 0').count(), 1)
    }, {
      'GET /routes': () => ({ body: { items: routes } }), 'GET /route-health': () => ({ body: { items: [], alerts: [] } }),
      'GET /routes/77/references': () => ({ body: { affected_groups: [] } }), 'DELETE /routes/77': async () => { routes = []; await erased.passed; return { status: 204 } },
    })
  }
})

test('the answer to a created provider keeps its counts', () => recordPage('Provider', async ({ server, store, row, edit, add, submitNew, submit, cancel, nameField, ids: [, other], settled }) => {
  const { answers } = Object.assign(server, { answers: gate() })
  await add('created')
  await submitNew()
  server.answers = null
  await cancel()
  server.rows = server.rows.map(item => item.id === 99 ? { ...item, model_count: 5, route_count: 4 } : item)
  await edit('two').click()
  await nameField.fill('moved')
  await submit(other)
  await row('created').getByText('5 / 4').waitFor()
  server.readFails = true
  answers.open()
  await settled()
  assert.equal(await row('created').getByText('5 / 4').count(), 1)
}))

test('the answer to an edit shows a later sync than the list, even if the list cannot be read again', async () => {
  for (const [before, after] of [['', 'synthetic outage'], ['synthetic outage', '']]) {
    await recordPage('Provider', async ({ page, server, row, edit, submit, nameField, visit, pageError, ids: [id], settled }) => {
      const synced = (last_sync_at, last_sync_error) => { server.rows = server.rows.map(item => item.id === id ? { ...item, last_sync_at, last_sync_error } : item) }
      const failed = page.locator('.summary-strip').getByText('同步失败')
      synced('2026-12-20T09:00:00Z', before)
      await visit('#/probe')
      await visit()
      await row('one').waitFor()
      assert.equal(await failed.count(), before ? 1 : 0)
      synced('2026-12-20T10:00:00Z', after)
      server.readFails = true
      await edit('one').click()
      await nameField.fill('renamed')
      await submit(id)
      await until(async () => assert.equal(await pageError.textContent(), '已保存，但列表刷新失败：synthetic failure'))
      await settled()
      assert.deepEqual([await row('renamed').getByText('synthetic outage').count(), await failed.count()], after ? [1, 1] : [0, 0])
    })
  }
})

test('the model dialog follows what its provider is known to be', async () => {
  for (const [before, after] of [['', 'synthetic outage'], ['synthetic outage', '']]) {
    await recordPage('Provider', async ({ server, dialog, row, edit, submit, cancel, nameField, visit, pageError, settled, ids: [id] }) => {
      const synced = (last_sync_at, last_sync_error) => { server.rows = server.rows.map(item => item.id === id ? { ...item, last_sync_at, last_sync_error } : item) }
      synced('2026-12-20T09:00:00Z', before)
      await visit('#/probe')
      await visit()
      synced('2026-12-20T10:00:00Z', after)
      server.answers = gate()
      await edit('one').click()
      await nameField.fill('renamed')
      await submit(id)
      await cancel()
      await row('one').getByRole('button', { name: '模型' }).click()
      await labelled(dialog, '手工模型名称').fill('draft')
      server.readFails = true
      server.answers.open()
      await dialog.getByRole('heading', { name: 'renamed · 已发现模型' }).waitFor()
      await pageError.waitFor()
      await settled()
      assert.equal(await dialog.getByText('最近一次同步失败').count(), after ? 1 : 0)
      assert.equal(await labelled(dialog, '手工模型名称').inputValue(), 'draft')
    }, { 'GET /providers/31/models': list(providerModel()) })
  }
})

test('a sync can be repeated only after its result was read', async () => {
  let record
  await recordPage('Provider', async ({ page, server, row, sent, settled }) => {
    record = () => { server.rows = server.rows.map(item => item.id === 31 ? { ...item, last_sync_at: '2026-12-20T10:00:00Z', last_sync_error: 'synthetic outage' } : item) }
    server.others = gate()
    await sent('POST /providers/31/sync', () => row('one').getByRole('button', { name: '同步' }).click())
    await row('one').getByText('synthetic outage').waitFor()
    assert.equal(await row('one').getByRole('button', { name: '同步中…' }).isDisabled(), true)
    server.others.open()
    await until(async () => assert.equal(await row('one').getByRole('button', { name: '同步', exact: true }).isDisabled(), false))
    await settled()
    assert.equal(await page.locator('.page-error').count(), 0) // the row tells it
  }, { 'POST /providers/31/sync': () => { record(); return failure } })
})

test('a probed provider that is saved late appears in the list open by then', async () => {
  const slow = gate()
  let saved = []
  const probed = { credentials_persisted: false, attempts: [{ protocol: 'openai', success: true, http_status: 200, duration_ms: 40, models: ['model-a'], model_details: [{ id: 'model-a' }] }] }
  await withWriteConsole({
    hash: '#/probe', now: NOW, routes: {
      'POST /tools/probe': () => ({ body: probed }), 'GET /routes': list(), 'GET /providers': () => ({ body: { items: saved } }),
      'POST /providers': async () => { await slow.passed; saved = [provider({ id: 99, name: 'late' })]; return { status: 201, body: { provider: saved[0], models: [], sync_error: '' } } },
    },
  }, async ({ page, requests, settled }) => {
    const field = name => labelled(page.locator('.tool-form-panel'), name)
    await field('Base URL').fill('https://late.invalid/v1')
    await field('API Key').fill('synthetic')
    await sentBy(requests, 'POST /tools/probe', () => page.getByRole('button', { name: '开始探测' }).click())
    await page.getByRole('button', { name: '保存为 Provider' }).click()
    await sentBy(requests, 'POST /providers', () => page.getByRole('dialog').getByRole('button', { name: '保存 Provider' }).click())
    await page.evaluate(() => { window.location.hash = '#/providers' })
    await page.getByText('还没有 Provider').waitFor()
    slow.open()
    await page.locator('main tbody').getByText('late', { exact: true }).waitFor()
    await settled()
  })
})

test('a created provider does not get back a route that was removed before its late answer', () => {
  let routed = route({ id: 77, route_alias: 'old-route' })
  return recordPage('Provider', async ({ page, dialog, server, row, sent, edit, add, submitNew, submit, cancel, nameField, ids: [, other], settled }) => {
    const { answers } = Object.assign(server, { answers: gate() })
    const count = values => { server.rows = server.rows.map(item => item.id === 99 ? { ...item, ...values } : item) }
    await add('created')
    await submitNew()
    count({ model_count: 1, route_count: 1 })
    server.created = server.rows.find(item => item.id === 99) // answers with what it read then
    server.answers = null
    await cancel()
    await edit('two').click()
    await nameField.fill('moved')
    await submit(other)
    await row('created').getByText('1 / 1').waitFor()
    await row('created').getByRole('button', { name: '模型' }).click()
    page.once('dialog', prompt => prompt.accept())
    count({ route_count: 0 })
    await sent('DELETE /routes/77', () => dialog.getByRole('button', { name: '取消启用' }).click())
    routed = null
    await row('created').getByText('1 / 0').waitFor()
    await dialog.getByRole('button', { name: '关闭' }).first().click()
    server.readFails = true
    answers.open()
    await settled()
    assert.equal(await row('created').getByText('1 / 0').count(), 1)
  }, { 'GET /providers/99/models': () => list(providerModel({ provider_id: 99, route: routed }))(), 'DELETE /routes/77': () => ({ status: 204 }) })
})

test('a provider moved to another server needs its key again', async () => {
  let refused = false
  await recordPage('Provider', async ({ dialog, edit, submit, closed, page, sent, ids: [id] }) => {
    const url = labelled(dialog, 'Base URL')
    const typed = dialog.locator('input[type=password]')
    const required = () => typed.evaluate(input => input.required)
    await edit('one').click()
    for (const [value, needed] of [['https://ONE.invalid:443/v2', false], ['http://one.invalid/v1', true], ['https://one.invalid:8443/v1', true], ['https://two.invalid/v1', true]]) {
      await url.fill(value)
      assert.equal(await required(), needed, value)
    }
    await dialog.getByRole('button', { name: '保存并探测' }).click()
    assert.equal(await typed.evaluate(input => input.matches(':invalid')), true)
    await typed.fill('replacement')
    const body = await submit(id)
    assert.deepEqual([body.base_url, body.api_key], ['https://two.invalid/v1', 'replacement'])
    await closed()
    // The gateway decides; the page may not know why.
    refused = true
    await edit('two').click()
    await sent('PATCH /providers/32', () => page.getByRole('button', { name: '保存并探测' }).click())
    await until(async () => assert.equal(await dialog.locator('.form-error').textContent(), '地址已指向另一台服务器，请重新输入 API Key。原 Key 没有被沿用。'))
  }, { 'PATCH /providers/32': () => refused ? { status: 400, body: { error: { message: 'key required', code: 'provider_key_required' } } } : failure })
})

test('saving one probed provider late leaves the next probe and its save dialog alone', async () => {
  for (const fails of [false, true]) {
    const slow = gate()
    const probed = { credentials_persisted: false, attempts: [{ protocol: 'openai', success: true, http_status: 200, duration_ms: 40, models: ['model-a'], model_details: [{ id: 'model-a' }] }] }
    await withWriteConsole({
      hash: '#/probe', now: NOW, routes: { 'POST /tools/probe': () => ({ body: probed }), 'POST /providers': async () => { await slow.passed; return fails ? failure : { status: 201, body: {} } } },
    }, async ({ page, requests, settled }) => {
      const field = name => labelled(page.locator('.tool-form-panel'), name)
      const dialog = page.getByRole('dialog')
      const probe = async (host, secret) => {
        await field('Base URL').fill(`https://${host}.invalid/v1`)
        await field('API Key').fill(secret)
        await sentBy(requests, 'POST /tools/probe', () => page.getByRole('button', { name: '开始探测' }).click())
        await page.getByRole('button', { name: '保存为 Provider' }).click()
      }
      await probe('first', 'first-key')
      await sentBy(requests, 'POST /providers', () => dialog.getByRole('button', { name: '保存 Provider' }).click())
      assert.equal(await dialog.getByRole('button', { name: '保存中…' }).isDisabled(), true)
      await dialog.getByRole('button', { name: '取消' }).click()
      await probe('second', 'second-key')
      await labelled(dialog, '备注').fill('draft')
      slow.open()
      await settled()
      await until(async () => assert.match(await page.locator('main').textContent(), fails ? /「first\.invalid」没有保存：synthetic failure/ : /「first\.invalid」已保存。/))
      assert.equal(await labelled(dialog, '备注').inputValue(), 'draft')
      assert.equal(await field('API Key').inputValue(), 'second-key')
    })
  }
})

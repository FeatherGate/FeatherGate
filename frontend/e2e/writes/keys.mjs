import assert from 'node:assert/strict'
import { test } from 'node:test'
import { key, list, provider, providerModel, route } from '../admin.fixture.mjs'
import { labelled, until } from '../harness.mjs'
import { CUT_OFF, gate, recordPage, SESSION, signInAgain } from './fixture.mjs'

test('a dialog left open with its page reports a failed save on return', () => recordPage('Key', async ({ page, server, row, edit, flagField, submit, visit, ids: [id], pageError }) => {
  await visit('#/probe')
  await visit()
  Object.assign(server, { writes: gate(), writeFails: true })
  await edit('one').click()
  await flagField.uncheck()
  await submit(id)
  await page.goBack()
  await visit()
  await row('one').waitFor()
  server.writes.open()
  await until(async () => assert.equal(await pageError.textContent(), '「one」没有保存：synthetic failure'))
}))

test('a key that was rotated is shown only as it works now, and nothing else is done to one being deleted', () => {
  let cut = false
  return recordPage('Key', async ({ page, dialog, server, row, edit, erase, sent, add, submitNew, submit, cancel, nameField, settled, ids: [id, other], pageError }) => {
    const rotate = async (id, text) => {
      page.once('dialog', prompt => prompt.accept())
      await sent(`POST /keys/${id}/rotate`, () => row(text).getByRole('button', { name: '轮换' }).click())
    }
    const answers = server.answers = gate()
    await add('created')
    await submitNew()
    server.answers = null
    await cancel()
    await edit('two').click()
    await nameField.fill('moved')
    await submit(other)
    await rotate(99, 'created')
    await until(async () => assert.equal(await dialog.locator('code').textContent(), 'sk-gw-abcdef-rotated-wxyz'))
    await dialog.getByRole('button', { name: '我已安全保存' }).click()
    answers.open()
    await settled()
    assert.equal(await dialog.count(), 0)

    cut = true
    await rotate(id, 'one')
    await until(async () => assert.match(await pageError.textContent(), /^「one」可能已经轮换：/))
    await until(async () => assert.equal(await edit('one').isDisabled(), false)) // read again

    server.writes = gate()
    await erase(id, 'one')
    assert.deepEqual(await row('one').getByRole('button').evaluateAll(buttons => buttons.map(button => button.disabled)), [true, true, true])
    server.writes.open()
    await until(async () => assert.equal(await row('one').count(), 0))
  }, Object.fromEntries([11, 99].map(id => [`POST /keys/${id}/rotate`, () => cut ? CUT_OFF : { body: { key: key({ id, name: 'created', revision: `${id}-1` }), secret: 'sk-gw-abcdef-rotated-wxyz' } }])))
})

test('a new key is named as stored, survives a stray Escape, and leaves the next draft alone', async () => {
  const waiting = [gate(), gate()]
  let created = 0
  const rows = [0, 1].map(index => key({ id: 13 + index, name: `stored-${index}` }))
  await recordPage('Key', async ({ page, dialog, server, nameField, cancel, add, submitNew, settled }) => {
    server.rows = [...server.rows, ...rows]
    for (const name of ['first', 'second']) {
      await add(name)
      await submitNew()
      await cancel()
    }
    await add('third')
    waiting[0].open()
    const shown = name => page.getByRole('dialog', { name: `API Key · ${name}` })
    await shown('stored-0').waitFor()
    waiting[1].open()
    await settled()
    await page.keyboard.press('Escape')
    for (const index of [0, 1]) {
      await until(async () => assert.equal(await shown(`stored-${index}`).locator('code').textContent(), `sk-gw-abcdef-${index}-wxyz`))
      await shown(`stored-${index}`).getByRole('button', { name: '我已安全保存' }).click()
    }
    assert.equal(await dialog.count(), 1)
    assert.equal(await nameField.inputValue(), 'third')
  }, { 'POST /keys': async () => { const index = created++; await waiting[index].passed; return { status: 201, body: { key: rows[index], secret: `sk-gw-abcdef-${index}-wxyz` } } } })
})

test('a key made or rotated is still shown after leaving the page, but not after signing out', async () => {
  for (const signedOut of [false, true]) {
    const slow = gate()
    const answer = (id, name) => async () => { await slow.passed; return { body: { key: key({ id, name }), secret: `sk-gw-abcdef-${name}-wxyz` } } }
    await recordPage('Key', async ({ page, dialog, server, row, sent, add, submitNew, cancel, closed, settled }) => {
      server.rows = [...server.rows, key({ id: 13, name: 'created' })]
      page.once('dialog', prompt => prompt.accept())
      await sent('POST /keys/11/rotate', () => row('one').getByRole('button', { name: '轮换' }).click())
      await add('new')
      await submitNew()
      await cancel()
      await page.getByRole('navigation', { name: '主导航' }).getByRole('button', { name: 'API 探测' }).click()
      if (signedOut) {
        await signInAgain(page, sent)
        slow.open()
        await settled()
        assert.equal(await dialog.count(), 0)
        return
      }
      slow.open()
      await until(async () => assert.equal(await dialog.count(), 1))
      const seen = []
      for (let index = 0; index < 2; index += 1) {
        seen.push(await dialog.locator('code').textContent())
        await dialog.getByRole('button', { name: '我已安全保存' }).click()
        if (!index) await dialog.waitFor()
      }
      assert.deepEqual(seen.sort(), ['sk-gw-abcdef-created-wxyz', 'sk-gw-abcdef-rotated-wxyz'])
      await closed()
    }, {
      'POST /keys/11/rotate': answer(11, 'rotated'), 'POST /keys': answer(13, 'created'), ...SESSION,
    })
  }
})

test('a write goes on when its page is left: it cannot be repeated on return, and its result is shown', async () => {
  const slow = gate()
  await recordPage('Key', async ({ page, dialog, server, row, sent, add, submitNew, cancel, closed }) => {
    const nav = name => page.getByRole('navigation', { name: '主导航' }).getByRole('button', { name }).click()
    const rotate = row('one').getByRole('button', { name: '轮换' })
    page.once('dialog', prompt => prompt.accept())
    await sent('POST /keys/11/rotate', () => rotate.click())
    server.writes = slow
    await add('created')
    await submitNew()
    await cancel()
    await nav('API 探测')
    await nav('API Keys')
    await row('one').waitFor()
    assert.equal(await rotate.isDisabled(), true)
    slow.open()
    for (let index = 0; index < 2; index += 1) await dialog.getByRole('button', { name: '我已安全保存' }).click()
    await closed()
    await row('created').waitFor()
    await until(async () => assert.equal(await rotate.isDisabled(), false))
  }, { 'POST /keys/11/rotate': async () => { await slow.passed; return { body: { key: key({ id: 11, name: 'one', revision: '11-2' }), secret: 'sk-gw-abcdef-rotated-wxyz' } } } })
})

test('a dialog that opens behind a new key gets neither the keyboard nor a click', async () => {
  const [rotated, details] = [gate(), gate()]
  await recordPage('Key', async ({ page, row, sent, settled }) => {
    page.once('dialog', prompt => prompt.accept())
    await sent('POST /keys/11/rotate', () => row('one').getByRole('button', { name: '轮换' }).click())
    await page.getByRole('navigation', { name: '主导航' }).getByRole('button', { name: 'Providers' }).click()
    await row('provider-one').getByRole('button', { name: '模型' }).click()
    await sent('POST /providers/31/models/41/refresh-metadata', () => page.getByRole('dialog').getByRole('button', { name: '启用', exact: true }).click())
    const [secret, enable] = [/^已轮换/, /^启用模型/].map(name => page.getByRole('dialog', { name }))
    const focused = dialog => dialog.evaluate(panel => panel.contains(document.activeElement))
    rotated.open()
    await secret.waitFor()
    details.open()
    await enable.waitFor()
    for (const press of ['Tab', 'Shift+Tab', 'Shift+Tab']) {
      assert.equal(await focused(secret), true)
      await page.keyboard.press(press)
    }
    await secret.getByRole('button', { name: '我已安全保存' }).focus()
    await page.keyboard.press('Enter')
    await until(async () => assert.equal(await secret.count(), 0))
    assert.equal(await focused(enable), true)
    await settled() // no route was created: the harness refuses writes it was not told of
  }, {
    'POST /keys/11/rotate': async () => { await rotated.passed; return { body: { key: key({ id: 11 }), secret: 'sk-gw-abcdef-rotated-wxyz' } } },
    'GET /providers': list(provider()), 'GET /providers/31/models': list(providerModel()),
    'POST /providers/31/models/41/refresh-metadata': async () => { await details.passed; return { body: providerModel() } },
  })
})

test('a key can be changed while the models cannot be read, and keeps its rules', () => {
  let broken = true
  const policy = { default: { mode: 'follow' }, models: { 'route-alpha': { mode: 'force', effort: 'high' } } }
  return recordPage('Key', async ({ page, dialog, server, edit, flagField, submit, sent, cancel, closed, ids: [id], settled }) => {
    server.rows[0] = { ...server.rows[0], permission_mode: 'selected', allowed_models: ['route-alpha'], reasoning_policy: policy }
    await page.reload()
    await settled()
    await edit('one').click()
    await dialog.getByText('没有读到模型目录。未主动修改').waitFor()
    await dialog.getByRole('radio', { name: '全部模型' }).check()
    await dialog.getByText(/可使用现在和以后公开的所有模型/).waitFor()
    await dialog.getByRole('radio', { name: '指定模型' }).check()
    const permission = dialog.locator('.selection-list--models input').first()
    await permission.uncheck()
    await dialog.getByText('还没有勾选模型。').waitFor()
    await permission.check()
    assert.equal(await dialog.getByText(/未公开|不可见|不被模型允许/).count(), 0)
    await flagField.uncheck()
    const body = await submit(id)
    assert.deepEqual([body.enabled, body.allowed_models, body.reasoning_policy], [false, ['route-alpha'], policy])
    await closed()
    await settled()
    await edit('one').click()
    broken = false
    await sent('GET /keys/reasoning-models', () => dialog.getByRole('button', { name: '重新读取' }).click())
    await dialog.getByText('公开线路').first().waitFor()
    assert.equal(await dialog.getByText('没有读到模型目录。').count(), 0)
    assert.equal(await labelled(dialog, '思考强度').inputValue(), 'high')
    await cancel()
  }, { 'GET /routes': list(route()), 'GET /keys/reasoning-models': () => broken ? { status: 503 } : list({ id: 'route-alpha', supported_reasoning_efforts: ['low', 'high'], capabilities: {} })() })
})

test('a new key stays on the screen only while the keys read afterwards confirm it', async () => {
  // `since` happens elsewhere, or here without an answer, before the creation is answered.
  const cases = {
    'rotated elsewhere': [({ store }) => store(99, { last4: 'next' }), false], 'deleted elsewhere': [({ server }) => { server.rows = server.rows.filter(row => row.id !== 99) }, false],
    'renamed elsewhere': [({ store }) => store(99, { name: 'renamed' }), true],
  }
  for (const [since, [change, works]] of Object.entries(cases)) {
    await recordPage('Key', async t => {
      const { answers } = Object.assign(t.server, { answers: gate() })
      await t.add('created')
      await t.submitNew()
      t.server.answers = null
      await t.cancel()
      change(t)
      answers.open()
      await t.settled()
      await until(async () => assert.equal(await t.dialog.count(), works ? 1 : 0, since))
    })
  }
})

test('a new key stays on the screen if the list read afterwards makes no sense', async () => {
  const rows = [null, {}, 7, { ...key({ id: 99, name: 'created' }), id: '99' }, ...[{ id: 0 }, { id: -99 }, { last4: undefined }, { last4: '' }, { last4: 'vwxyz' }, { display_prefix: '' }, { display_prefix: 'sk-gw-other' }, { display_prefix: 'sk-gw-other-1' }].map(values => key({ id: 99, name: 'created', ...values }))].map(row => ({ body: { items: [key({ id: 11, name: 'one' }), row] } }))
  for (const answer of [{ body: {} }, { status: 204 }, { body: '<html>', headers: { 'Content-Type': 'text/html' } }, ...rows]) {
    let broken = false
    await recordPage('Key', async ({ dialog, add, submitNew, settled, pageError }) => {
      await add('created')
      broken = true
      await submitNew()
      await until(async () => assert.equal(await pageError.textContent(), '已保存，但列表刷新失败：网关返回的 Key 列表不完整。'))
      await settled()
      assert.equal(await dialog.locator('code').textContent(), 'sk-gw-abcdef-synthetic-wxyz')
    }, { 'GET /keys': () => broken ? answer : list(key({ id: 11, name: 'one' }))() })
  }
})

test('models read before do not judge a key read later', () => {
  let broken = false
  return recordPage('Key', async ({ dialog, store, edit, nameField, flagField, submit, cancel, closed, ids: [id], settled }) => {
    await settled()
    await edit('one').click()
    await nameField.fill('draft')
    store(id, { reasoning_policy: { default: { mode: 'follow' }, models: { 'route-alpha': { mode: 'force', effort: 'high' } } } })
    broken = true
    await submit(id) // refused as outdated
    await cancel()
    await settled()
    await edit('one').click()
    await dialog.getByRole('button', { name: '重新读取' }).waitFor()
    await flagField.uncheck()
    const body = await submit(id)
    assert.deepEqual([body.revision, body.enabled, body.reasoning_policy.models['route-alpha'].effort], [`${id}-2`, false, 'high'])
    await closed()
  }, { 'GET /routes': list(route()), 'GET /keys/reasoning-models': () => broken ? { status: 503 } : list({ id: 'route-alpha', supported_reasoning_efforts: ['low'], capabilities: {} })() })
})

test('models a key may use but that are no longer public can be seen and revoked', () => recordPage('Key', async ({ page, dialog, server, edit, submit, settled, ids: [id] }) => {
  server.rows[0] = { ...server.rows[0], permission_mode: 'selected', allowed_models: ['retired', 'hidden-route'] }
  await page.reload()
  await settled()
  await edit('one').click()
  const permission = name => labelled(dialog.locator('.selection-list--models'), `${name}已授权但当前未公开`)
  assert.equal(await permission('retired').isChecked(), true)
  await permission('retired').uncheck()
  assert.equal(await permission('retired').count(), 1) // so it can be granted again
  assert.deepEqual((await submit(id)).allowed_models, ['hidden-route'])
}))

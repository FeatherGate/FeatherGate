import assert from 'node:assert/strict'
import { test } from 'node:test'
import { list, providerModel, route } from '../admin.fixture.mjs'
import { labelled, until } from '../harness.mjs'
import { CUT_OFF, failure, gate, modelsPage, recordPage, SESSION, signInAgain } from './fixture.mjs'

test('a model enabled late is not listed under another provider, whose models cannot be read', () => modelsPage({
  others: { 'POST /providers/31/models/41/refresh-metadata': () => ({ body: providerModel({ upstream_model: 'alpha' }) }) },
  api: { 'POST /routes': ({ body }) => ({ status: 201, body: route({ id: 77, ...body }) }) },
}, async ({ page, dialog, sent, button, leave, state, slow, settled }) => {
  await sent('POST /providers/31/models/41/refresh-metadata', () => button('启用').click())
  const editor = page.getByRole('dialog', { name: /^启用模型/ })
  await labelled(editor, '下游 model ID').fill('route-new')
  await sent('POST /routes', () => editor.getByRole('button', { name: '创建 Route' }).click())
  await editor.getByRole('button', { name: '取消' }).click()
  state.fails = true
  await leave(false, 'two')
  await dialog.getByText('synthetic failure').waitFor()
  slow.open()
  await settled()
  assert.equal(await dialog.getByText('alpha', { exact: true }).count(), 0)
  assert.equal(await button('取消启用').count(), 0)
}))

test('a route saved late gives way to what was read of it since', async () => {
  const saving = gate()
  let stored = route({ id: 77, route_alias: 'old', revision: '77-1' }), broken = false
  await recordPage('Provider', async ({ page, dialog, row, sent, visit, settled }) => {
    await visit('#/routes')
    await page.locator('main tbody tr').filter({ hasText: 'old' }).getByRole('button', { name: '编辑' }).click()
    await labelled(dialog, 'Route 别名').fill('bravo')
    await sent('PATCH /routes/77', () => dialog.getByRole('button', { name: '保存 Route' }).click())
    await dialog.getByRole('button', { name: '取消' }).last().click()
    stored = { ...stored, route_alias: 'charlie', enabled: false, revision: '77-3' } // by another window
    await visit()
    await row('one').getByRole('button', { name: '模型' }).click()
    await dialog.getByText('charlie').waitFor()
    broken = true
    await sent('GET /providers/31/models', () => saving.open())
    await settled()
    const disable = dialog.getByRole('button', { name: '取消启用' })
    assert.deepEqual([await dialog.getByText('charlie').count(), await dialog.getByText('bravo').count(), await dialog.locator('.is-disabled').count(), await disable.isDisabled()], [1, 0, 1, true])
    broken = false
    await dialog.getByRole('button', { name: '重新读取' }).click()
    await until(async () => assert.equal(await disable.isDisabled(), false))
    page.once('dialog', prompt => { assert.match(prompt.message(), /「charlie」/); return prompt.dismiss() })
    await disable.click()
  }, {
    'GET /routes': () => ({ body: { items: [stored] } }), 'GET /route-health': () => ({ body: { items: [], alerts: [] } }),
    'PATCH /routes/77': async () => { const saved = { ...stored, route_alias: 'bravo', revision: '77-2' }; await saving.passed; return { body: saved } },
    'GET /providers/31/models': () => broken ? failure : { body: { items: [providerModel({ route: stored })] } },
  })
})

test('a route created late does not come back after it was seen deleted', () => modelsPage({
  others: { 'POST /providers/31/models/41/refresh-metadata': () => ({ body: providerModel({ upstream_model: 'alpha' }) }) },
  api: { 'POST /routes': () => ({ status: 201, body: route({ id: 78, route_alias: 'made' }) }) },
}, async ({ page, dialog, sent, button, leave, state, slow, settled }) => {
  await sent('POST /providers/31/models/41/refresh-metadata', () => button('启用').click())
  const editor = page.getByRole('dialog', { name: /^启用模型/ })
  await sent('POST /routes', () => editor.getByRole('button', { name: '创建 Route' }).click())
  await editor.getByRole('button', { name: '取消' }).click()
  const [bare] = state.alpha
  state.alpha = [{ ...bare, route: route({ id: 78, route_alias: 'made' }) }]
  await leave(false, 'one')
  await dialog.getByText('made').waitFor()
  state.alpha = [bare] // by another window
  await leave(false, 'one')
  await button('启用').waitFor()
  state.fails = true
  slow.open()
  await dialog.getByText('synthetic failure').waitFor()
  await settled()
  assert.deepEqual([await dialog.getByText('made').count(), await button('取消启用').count(), await button('启用').isDisabled()], [0, 0, true])
  state.fails = false
  await button('重新读取').click()
  await until(async () => assert.equal(await button('启用').isDisabled(), false))
}))

test('a route that may have been created cannot be created again until its model was read', async () => {
  for (const answer of [failure, CUT_OFF, { status: 400, body: { error: 'synthetic refusal' } }]) {
    const refused = answer.status === 400
    let made = null, broken = false
    await recordPage('Provider', async ({ page, dialog, row, sent, settled }) => {
      await row('one').getByRole('button', { name: '模型' }).click()
      await sent('POST /providers/31/models/41/refresh-metadata', () => dialog.getByRole('button', { name: '启用', exact: true }).click())
      const editor = page.getByRole('dialog', { name: /^启用模型/ })
      const alias = labelled(editor, '下游 model ID'), create = editor.getByRole('button', { name: '创建 Route' }), again = editor.getByRole('button', { name: '重新读取' })
      await alias.fill('draft')
      broken = true
      await sent('POST /routes', () => create.click())
      await editor.getByRole('alert').waitFor()
      await settled()
      assert.equal(await alias.inputValue(), 'draft')
      assert.deepEqual([await create.isDisabled(), await again.count()], refused ? [false, 0] : [true, 1])
      if (refused) return
      await alias.fill('other')
      await alias.press('Enter') // a second write would be unexpected
      broken = false
      await again.click()
      await until(async () => assert.match(await editor.getByRole('alert').textContent(), /这个模型已启用为 Route「renamed」/))
      assert.deepEqual([await create.isDisabled(), await again.count(), await alias.inputValue()], [true, 0, 'other'])
      await alias.press('Enter')
      await settled()
    }, {
      'POST /providers/31/models/41/refresh-metadata': () => ({ body: providerModel() }),
      'POST /routes': () => { if (!refused) made = route({ id: 78, route_alias: 'renamed' }); return answer },
      'GET /routes': () => broken ? failure : { body: { items: made ? [made] : [] } }, 'GET /providers/31/models': () => broken ? failure : { body: { items: [providerModel({ route: made })] } },
    })
  }
})

test('a write that ends after signing in again is shown, or locks what it may have changed', async () => {
  const other = route({ id: 77, route_alias: 'old', revision: '77-1' }), made = route({ id: 78, route_alias: 'made' })
  const writes = {
    details: { match: 'POST /providers/31/models/41/refresh-metadata', stored: { context_window_tokens: 256_000 }, text: '256k' },
    route: { match: 'PATCH /routes/77', route: other, stored: { route: { ...other, route_alias: 'bravo', revision: '77-2' } }, text: 'bravo' },
    enable: { match: 'POST /routes', stored: { route: made }, text: 'made' },
    disable: { match: 'DELETE /routes/77', route: other, stored: { route: null }, text: '启用' },
  }
  for (const [what, { match, stored, text, ...initial }] of Object.entries(writes)) {
    for (const [fails, early] of [[false, true], [true, true], [false, false]]) {
      const slow = gate()
      let model = providerModel({ upstream_model: 'alpha', context_window_tokens: 128_000, ...initial }), broken = false, reading = null
      const label = `${what}, ${fails}, ${early}`
      await recordPage('Provider', async ({ page, dialog, row, sent, visit, settled }) => {
        const open = () => row('one').getByRole('button', { name: '模型' }).click()
        const button = name => dialog.getByRole('button', { name, exact: true })
        if (what === 'route') {
          await visit('#/routes')
          await page.locator('main tbody tr').filter({ hasText: 'old' }).getByRole('button', { name: '编辑' }).click()
          await labelled(dialog, 'Route 别名').fill('bravo')
          await sent(match, () => dialog.getByRole('button', { name: '保存 Route' }).click())
          await dialog.getByRole('button', { name: '取消' }).last().click()
        } else {
          await open()
          if (what === 'details') await sent(match, () => button('启用').click())
          if (what === 'disable') {
            page.once('dialog', prompt => prompt.accept())
            await sent(match, () => button('取消启用').click())
          }
          if (what === 'enable') {
            await sent('POST /providers/31/models/41/refresh-metadata', () => button('启用').click())
            const editor = page.getByRole('dialog', { name: /^启用模型/ })
            await sent(match, () => editor.getByRole('button', { name: '创建 Route' }).click())
            await editor.getByRole('button', { name: '取消' }).click()
          }
          await button('关闭').first().click()
        }
        await signInAgain(page, sent)
        await visit()
        if (!early) reading = gate()
        await sent('GET /providers/31/models', open)
        if (early) await dialog.getByText('alpha', { exact: true }).waitFor()
        const slowRead = reading
        reading = null
        broken = fails
        if (what === 'details') slow.open() // which changes nothing the providers show
        else await sent('GET /providers', () => slow.open())
        slowRead?.open()
        if (fails) {
          await button('重新读取').waitFor()
          await settled()
          for (const item of await dialog.locator('.model-actions button').all()) if (what !== 'disable') assert.equal(await item.isDisabled(), true, label)
          broken = false
          await button('重新读取').click()
        }
        const actions = dialog.locator('.model-actions button').first()
        await until(async () => assert.ok((await dialog.getByRole('row').nth(1).textContent()).includes(text), label))
        await until(async () => assert.equal(await actions.isDisabled(), false, label))
        await settled()
        assert.ok((await dialog.getByRole('row').nth(1).textContent()).includes(text), label)
      }, {
        ...SESSION, 'GET /routes': () => ({ body: { items: model.route ? [model.route] : [] } }), 'GET /route-health': () => ({ body: { items: [], alerts: [] } }),
        'GET /providers/31/models': async () => { const body = { items: [model] }; if (broken) return failure; await reading?.passed; return { body } },
        'POST /providers/31/models/41/refresh-metadata': () => ({ body: model }),
        [match]: async () => {
          await slow.passed
          model = { ...model, ...stored }
          return { details: { body: model }, route: { body: model.route }, enable: { status: 201, body: made }, disable: { status: 204 } }[what]
        },
      })
    }
  }
})

test('a model that is gone cannot be enabled from a form opened before', async () => {
  for (const [how, back] of [['asked', false], ['asked', true], ['meanwhile', true]]) {
    const saving = gate(), other = route({ id: 77, route_alias: 'other', revision: '77-1' })
    let models = [providerModel({ id: 41, upstream_model: 'alpha', missing_streak: 5 }), providerModel({ id: 42, upstream_model: 'beta', route: other })], broken = false
    await recordPage('Provider', async ({ page, dialog, row, sent, visit, settled }) => {
      if (how === 'meanwhile') {
        await visit('#/routes')
        await page.locator('main tbody tr').filter({ hasText: 'other' }).getByRole('button', { name: '编辑' }).click()
        await labelled(dialog, 'Route 别名').fill('renamed')
        await sent('PATCH /routes/77', () => dialog.getByRole('button', { name: '保存 Route' }).click())
        await dialog.getByRole('button', { name: '取消' }).last().click()
        await visit()
      }
      await row('one').getByRole('button', { name: '模型' }).click()
      await sent('POST /providers/31/models/41/refresh-metadata', () => dialog.getByRole('button', { name: '启用', exact: true }).click())
      const editor = page.getByRole('dialog', { name: /^启用模型/ })
      const alias = labelled(editor, '下游 model ID'), create = editor.getByRole('button', { name: '创建 Route' })
      await alias.fill('draft')
      if (how === 'asked') {
        broken = true
        await sent('POST /routes', () => create.click())
        await editor.getByRole('button', { name: '重新读取' }).waitFor()
        broken = false
      }
      models = [...models.slice(1), ...(back ? [providerModel({ id: 81, upstream_model: 'alpha' })] : [])]
      if (how === 'asked') await editor.getByRole('button', { name: '重新读取' }).click()
      else await sent('GET /providers/31/models', () => saving.open())
      await until(async () => assert.match(await editor.getByRole('alert').textContent(), /这个模型已不在列表中/))
      await settled()
      assert.equal(await create.isDisabled(), true)
      await alias.press('Enter') // a write would be unexpected
      await settled()
      assert.equal(await alias.inputValue(), 'draft')
    }, {
      'POST /providers/31/models/41/refresh-metadata': () => ({ status: 502, body: { error: 'no details' } }), 'POST /routes': () => failure,
      'GET /routes': () => broken ? failure : { body: { items: [other] } }, 'GET /route-health': () => ({ body: { items: [], alerts: [] } }), 'GET /providers/31/models': () => broken ? failure : { body: { items: models } },
      'PATCH /routes/77': async () => { await saving.passed; return { body: { ...other, route_alias: 'renamed', revision: '77-2' } } },
    })
  }
})

test('an alias is free again once its route was removed, even if the routes cannot be read', async () => {
  let taken = route({ id: 77, route_alias: 'upstream-alpha' }), broken = false
  await recordPage('Provider', async ({ page, dialog, row, sent, settled }) => {
    await row('one').getByRole('button', { name: '模型' }).click()
    page.once('dialog', prompt => prompt.accept())
    broken = true
    await sent('DELETE /routes/77', () => dialog.getByRole('button', { name: '取消启用' }).click())
    await sent('POST /providers/31/models/41/refresh-metadata', () => dialog.getByRole('button', { name: '启用', exact: true }).click())
    const editor = page.getByRole('dialog', { name: /^启用模型/ })
    assert.equal(await labelled(editor, '下游 model ID').inputValue(), 'upstream-alpha')
    await settled()
    assert.deepEqual([await editor.getByText('该别名已被').count(), await editor.getByRole('button', { name: '创建 Route' }).isDisabled()], [0, false])
  }, {
    'GET /routes': () => broken ? failure : { body: { items: [taken] } }, 'DELETE /routes/77': () => { taken = null; return { status: 204 } },
    'POST /providers/31/models/41/refresh-metadata': () => ({ body: providerModel() }), 'GET /providers/31/models': () => ({ body: { items: [providerModel({ route: taken })] } }),
  })
})

test('a removal is shown wherever the model is listed by then, but spares a route made since', async () => {
  const old = route({ id: 77, route_alias: 'old-route' })
  for (const over of [true, false]) {
    for (const what of ['route', 'model', 'replaced']) {
      const path = what === 'model' ? '/providers/31/models/41' : '/routes/77'
      await modelsPage({ alpha: { route: old, missing_streak: 5 }, api: { [`DELETE ${path}`]: () => ({ status: 204 }) } }, async ({ dialog, sent, button, confirmed, leave, state, slow, settled }) => {
        const remove = () => button(what === 'model' ? '删除缺失模型' : '取消启用')
        await confirmed(() => sent(`DELETE ${path}`, () => remove().click()))
        if (what === 'replaced') state.alpha = [{ ...state.alpha[0], route: route({ id: 78, route_alias: 'new-route' }) }]
        await leave(over, 'one')
        await dialog.getByText(what === 'replaced' ? 'new-route' : 'old-route').waitFor()
        state.fails = true
        slow.open()
        await dialog.getByText('synthetic failure').waitFor()
        await settled()
        assert.equal(await dialog.getByText('new-route').count(), what === 'replaced' ? 1 : 0)
        assert.equal(await remove().count(), what === 'replaced' ? 1 : 0)
      })
    }
  }
})

test('a model enabled by a page that was left is shown as such by the one open now', () => {
  let enabled = null
  const slow = gate()
  return recordPage('Provider', async ({ page, dialog, row, sent, visit, settled }) => {
    const models = () => row('one').getByRole('button', { name: '模型' }).click()
    const enable = dialog.getByRole('button', { name: '启用', exact: true })
    await models()
    await sent('POST /providers/31/models/41/refresh-metadata', () => enable.click())
    const editor = page.getByRole('dialog', { name: /^启用模型/ })
    await labelled(editor, '下游 model ID').fill('route-new')
    await sent('POST /routes', () => editor.getByRole('button', { name: '创建 Route' }).click())
    await editor.getByRole('button', { name: '取消' }).click()
    await dialog.getByRole('button', { name: '关闭' }).first().click()
    await visit('#/probe')
    await visit()
    await models()
    await settledModels(enable)
    slow.open()
    await dialog.getByRole('button', { name: '取消启用' }).waitFor()
    await settled()
    assert.equal(await enable.count(), 0)
  }, {
    'GET /providers/31/models': () => list(providerModel({ route: enabled }))(), 'POST /providers/31/models/41/refresh-metadata': () => ({ body: providerModel() }),
    'POST /routes': async ({ body }) => { await slow.passed; enabled = route({ id: 77, ...body }); return { status: 201, body: enabled } },
  })
})
const settledModels = async enable => { await enable.waitFor(); assert.equal(await enable.isDisabled(), true) }

test('an enabled model is shown as such even if the models cannot be read again', () => {
  let broken = false
  return recordPage('Provider', async ({ page, dialog, row, sent }) => {
    await row('one').getByRole('button', { name: '模型' }).click()
    await sent('POST /providers/31/models/41/refresh-metadata', () => dialog.getByRole('button', { name: '启用', exact: true }).click())
    const enable = page.getByRole('dialog', { name: /^启用模型/ })
    await labelled(enable, '下游 model ID').fill('route-new')
    broken = true
    await sent('POST /routes', () => enable.getByRole('button', { name: '创建 Route' }).click())
    await until(async () => assert.equal(await dialog.count(), 1))
    await dialog.getByText('synthetic failure').waitFor()
    assert.equal(await dialog.getByRole('button', { name: '取消启用' }).count(), 1)
    assert.equal(await dialog.getByRole('button', { name: '启用', exact: true }).count(), 0)
  }, {
    'GET /providers/31/models': () => broken ? failure : list(providerModel())(), 'POST /providers/31/models/41/refresh-metadata': () => ({ body: providerModel() }),
    'POST /routes': ({ body }) => ({ status: 201, body: route({ id: 77, ...body }) }),
  })
})

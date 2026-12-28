import assert from 'node:assert/strict'
import { test } from 'node:test'
import { list, providerModel, route } from '../admin.fixture.mjs'
import { labelled, until } from '../harness.mjs'
import { failure, gate, modelsPage, recordPage, SESSION, signInAgain } from './fixture.mjs'

test('details of a model that arrive late do not reach the models of another provider', () => modelsPage({
  api: { 'POST /providers/31/models/41/refresh-metadata': () => ({ body: providerModel({ upstream_model: 'alpha' }) }) },
}, async ({ dialog, sent, button, leave, slow, settled }) => {
  await sent('POST /providers/31/models/41/refresh-metadata', () => button('启用').click())
  await leave(true, 'two')
  await dialog.getByText('beta', { exact: true }).waitFor()
  slow.open()
  await settled()
  assert.deepEqual([await dialog.count(), await dialog.getByText('alpha', { exact: true }).count()], [1, 0])
}))

test('model details stay as they were found when a list read before arrives', async () => {
  const [saving, details] = [gate(), gate()]
  const other = route({ id: 78, route_alias: 'other' })
  let alpha = providerModel({ upstream_model: 'alpha', context_window_tokens: 128_000 }), holding = false, saved = false, release
  await recordPage('Provider', async ({ page, dialog, row, sent, visit, settled }) => {
    await visit('#/routes')
    await row('one').waitFor({ state: 'detached' })
    await page.locator('main tbody tr').filter({ hasText: 'other' }).getByRole('button', { name: '编辑' }).click()
    await labelled(dialog, 'Route 别名').fill('renamed')
    await sent('PATCH /routes/78', () => dialog.getByRole('button', { name: '保存 Route' }).click())
    await dialog.getByRole('button', { name: '取消' }).last().click()
    await visit()
    await row('one').getByRole('button', { name: '模型' }).click()
    const enable = dialog.getByRole('button', { name: '启用', exact: true })
    await sent('POST /providers/31/models/41/refresh-metadata', () => enable.click())
    holding = true
    await sent('GET /providers/31/models', () => saving.open())
    details.open()
    const form = page.getByRole('dialog', { name: /^启用模型/ })
    await until(async () => assert.equal(await labelled(form, '上下文窗口').inputValue(), '256000'))
    await form.getByRole('button', { name: '取消' }).click()
    holding = false
    await sent('GET /providers/31/models', () => release()) // which of both is newer, only another list tells
    await settled()
    assert.deepEqual([await dialog.getByText('256k').count(), await dialog.getByText('128k').count(), await dialog.getByText('renamed').count()], [1, 0, 1])
    assert.equal(await enable.isDisabled(), false)
  }, {
    'GET /routes': () => ({ body: { items: [other] } }), 'GET /route-health': () => ({ body: { items: [], alerts: [] } }),
    'PATCH /routes/78': async () => { await saving.passed; saved = true; return { body: { ...other, route_alias: 'renamed' } } },
    'GET /providers/31/models': async () => {
      const body = { items: [alpha, providerModel({ id: 42, upstream_model: 'beta', context_window_tokens: 64_000, route: { ...other, route_alias: saved ? 'renamed' : 'other' } })] }
      if (holding) await new Promise(done => { release = done })
      return { body }
    },
    'POST /providers/31/models/41/refresh-metadata': async () => { await details.passed; alpha = { ...alpha, context_window_tokens: 256_000 }; return { body: alpha } },
  })
})

const found = providerModel({ upstream_model: 'alpha', context_window_tokens: 256_000 })

test('details of a model that arrive late give way to a list read since', async () => {
  for (const [name, elsewhere] of Object.entries({ more: { context_window_tokens: 512_000 }, less: { context_window_tokens: 64_000 }, manual: { source: 'manual' }, same: {} })) {
    for (const fails of [false, true]) {
      await modelsPage({ alpha: { context_window_tokens: 128_000 }, api: { 'POST /providers/31/models/41/refresh-metadata': () => ({ body: found }) } }, async ({ dialog, sent, button, leave, state, slow, settled }) => {
        await sent('POST /providers/31/models/41/refresh-metadata', () => button('启用').click())
        state.alpha = [{ ...found, ...elsewhere }] // by another window
        await leave(false, 'one')
        const text = { more: '512k', less: '64k', manual: '手工', same: '256k' }[name]
        await dialog.getByText(text, { exact: true }).first().waitFor()
        state.fails = fails
        slow.open()
        await settled()
        assert.ok(await dialog.getByText(text, { exact: true }).count(), name)
        const locked = fails && name !== 'same'
        assert.equal(await button('启用').isDisabled(), locked, name)
        if (!locked) return
        state.fails = false
        await button('重新读取').click()
        await until(async () => assert.equal(await button('启用').isDisabled(), false))
        assert.ok(await dialog.getByText(text, { exact: true }).count(), name)
      })
    }
  }
})

test('a model that another window enabled is not offered again', async () => {
  let model = providerModel({ upstream_model: 'alpha' })
  await recordPage('Provider', async ({ page, dialog, row, sent, settled }) => {
    await row('one').getByRole('button', { name: '模型' }).click()
    const enable = dialog.getByRole('button', { name: '启用', exact: true })
    await enable.waitFor()
    model = { ...model, context_window_tokens: 256_000, route: route({ id: 78, route_alias: 'from-b' }) }
    await sent('POST /providers/31/models/41/refresh-metadata', () => enable.click())
    await dialog.getByText('「alpha」已启用为 Route「from-b」。').waitFor()
    await settled()
    assert.deepEqual([await page.getByRole('dialog').count(), await dialog.getByRole('button', { name: '取消启用' }).isDisabled(), await dialog.getByText('256k').count()], [1, false, 1])
    for (const [now, text] of [[{ route: route({ id: 78, route_alias: 'changed' }) }, '「alpha」已启用为 Route「changed」。'], [{ route: null }, null]]) {
      model = { ...model, ...now }
      await sent('POST /providers/31/sync', () => dialog.getByRole('button', { name: '立即同步' }).click())
      if (text) await dialog.getByText(text).waitFor()
      else await until(async () => assert.equal(await dialog.getByText('已启用为 Route').count(), 0))
    }
  }, { 'GET /providers/31/models': () => ({ body: { items: [model] } }), 'POST /providers/31/models/41/refresh-metadata': () => ({ body: model }), 'POST /providers/31/sync': () => ({ body: {} }) })
})

test('late details of a model neither hide nor link to a route that was read since', async () => {
  const stale = route({ id: 78, route_alias: 'from-b' })
  for (const [what, current] of [['renamed', route({ id: 78, route_alias: 'new-name' })], ['removed', null]]) {
    for (const again of [false, true]) {
      for (const fails of [false, true]) {
        const label = `${what}, ${again ? 'signed in again, ' : ''}${fails ? 'then nothing' : 'then the list'}`
        const details = gate(), lists = []
        let model = providerModel({ upstream_model: 'alpha' }), holding = false
        await recordPage('Provider', async ({ page, dialog, row, sent, visit, settled }) => {
          const open = () => row('one').getByRole('button', { name: '模型' }).click()
          const link = dialog.locator('.gw-model-route')
          await open()
          await sent('POST /providers/31/models/41/refresh-metadata', () => dialog.getByRole('button', { name: '启用', exact: true }).click())
          await dialog.getByRole('button', { name: '关闭' }).first().click()
          if (again) {
            await signInAgain(page, sent)
            await visit()
          }
          model = { ...model, route: current } // by another window
          holding = true
          await sent('GET /providers/31/models', open)
          // Sync is blocked by the detail probe, even across sign-in, but not by the pending list.
          const sync = dialog.getByRole('button', { name: '立即同步', exact: true })
          assert.equal(await sync.isDisabled(), true, label)
          details.open()
          await until(async () => assert.equal(await sync.isDisabled(), false, label))
          await sent('GET /providers/31/models', () => lists[0]()) // the two differ, so it is read once more
          await until(async () => assert.equal(await link.count(), current ? 1 : 0, label))
          if (fails) {
            lists[1](failure)
            await settled()
          }
          assert.equal(await dialog.getByText('from-b').count(), 0, label)
          if (current) {
            assert.deepEqual([await link.getByText('new-name').count(), await link.getAttribute('href')], [1, null], label)
            await link.click()
            assert.equal(await dialog.count(), 1, label)
          }
          for (const button of await dialog.locator('.model-actions button').all()) assert.equal(await button.isDisabled(), true, label)
          holding = false
          if (fails) await dialog.getByRole('button', { name: '重新读取' }).click()
          else lists[1]()
          await until(async () => assert.equal(await dialog.locator('.model-actions button').first().isDisabled(), false, label))
          if (current) assert.equal(await link.getAttribute('href'), '#/routes?q=new-name', label)
          else assert.equal(await link.count(), 0, label)
        }, {
          ...SESSION,
          'POST /providers/31/models/41/refresh-metadata': async () => { await details.passed; return { body: { ...model, route: stale } } },
          'GET /providers/31/models': () => {
            const answer = { body: { items: [model] } }
            return holding ? new Promise(done => lists.push(other => done(other ?? answer))) : answer
          },
        })
      }
    }
  }
})

test('model details that arrive after the list was left open nothing, even if it was opened again', async () => {
  for (const next of ['another', 'again']) {
    for (const fails of [false, true]) {
      const slow = gate()
      await recordPage('Provider', async ({ page, dialog, row, sent, settled }) => {
        const models = () => row('one').getByRole('button', { name: '模型' }).click()
        await models()
        await sent('POST /providers/31/models/41/refresh-metadata', () => dialog.getByRole('button', { name: '启用', exact: true }).click())
        await dialog.getByRole('button', { name: '关闭' }).first().click()
        if (next === 'another') await row('two').getByRole('button', { name: '编辑' }).click()
        else {
          await models()
          await labelled(dialog, '手工模型名称').fill('typed')
        }
        slow.open()
        await settled()
        assert.deepEqual(await dialog.evaluateAll(items => items.map(item => item.getAttribute('aria-label'))), [next === 'another' ? '编辑 Provider' : 'one · 已发现模型'])
        if (next === 'another') return
        assert.equal(await labelled(dialog, '手工模型名称').inputValue(), 'typed')
        assert.equal(await dialog.getByText('late-model').count(), 0) // the list read since tells otherwise
      }, {
        'GET /providers/31/models': list(providerModel()),
        'POST /providers/31/models/41/refresh-metadata': async () => { await slow.passed; return fails ? failure : { body: providerModel({ upstream_model: 'late-model' }) } },
      })
    }
  }
})

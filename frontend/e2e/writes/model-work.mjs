import assert from 'node:assert/strict'
import { test } from 'node:test'
import { providerModel, route } from '../admin.fixture.mjs'
import { labelled, until } from '../harness.mjs'
import { conflict, failure, gate, modelsPage, recordPage, SETTINGS } from './fixture.mjs'

test('what ends for one provider leaves the models of another alone', async () => {
  const cases = {
    sync: ['POST /providers/31/sync', { body: {} }],
    typed: ['POST /providers/31/models', { status: 201, body: {} }],
    route: ['DELETE /routes/77', { status: 204 }],
    enable: ['POST /routes', conflict],
  }
  for (const [what, [match, answer]] of Object.entries(cases)) {
    await modelsPage({
      alpha: { route: what === 'route' ? route({ id: 77 }) : null },
      others: { 'POST /providers/31/models/41/refresh-metadata': () => ({ body: providerModel({ upstream_model: 'alpha' }) }) }, api: { [match]: () => answer },
    }, async ({ page, dialog, sent, button, confirmed, leave, state, slow, settled }) => {
      if (what === 'sync') await sent(match, () => button('立即同步').click())
      if (what === 'route') await confirmed(() => sent(match, () => button('取消启用').click()))
      if (what === 'typed') {
        await labelled(dialog, '手工模型名称').fill('gamma')
        await sent(match, () => button('添加手工模型').click())
        await labelled(dialog, '手工模型名称').fill('')
      }
      if (what === 'enable') {
        await sent('POST /providers/31/models/41/refresh-metadata', () => button('启用').click())
        const editor = page.getByRole('dialog', { name: /^启用模型/ })
        await sent(match, () => editor.getByRole('button', { name: '创建 Route' }).click())
        await editor.getByRole('button', { name: '取消' }).click()
      }
      await leave(false, 'two')
      await dialog.getByText('beta', { exact: true }).waitFor()
      state.fails = true // for any list of models read from now on
      slow.open()
      await settled()
      assert.deepEqual([await dialog.getByText('beta', { exact: true }).count(), await dialog.getByText('synthetic failure').count()], [1, 0], what)
    })
  }
})

test('an earlier manual addition leaves a reopened catalog and its search alone', () =>
  modelsPage({ api: { 'POST /providers/31/models': () => ({ status: 201, body: {} }) } },
    async ({ dialog, sent, button, leave, slow, settled }) => {
      const input = labelled(dialog, '手工模型名称')
      const search = dialog.getByRole('searchbox')
      try {
        await input.fill('new-model')
        await sent('POST /providers/31/models', () => button('添加手工模型').click())
        await leave(false, 'one')
        await input.fill('new-model')
        await search.fill('alpha')
      } finally { slow.open() }
      await settled()
      assert.equal(await input.inputValue(), 'new-model')
      assert.equal(await search.inputValue(), 'alpha')
    }))

test('the models of a provider are changed one thing at a time, whichever page began it', async () => {
  const cases = {
    sync: ['POST /providers/31/sync', { body: {} }],
    typed: ['POST /providers/31/models', { status: 201, body: {} }],
    details: ['POST /providers/31/models/41/refresh-metadata', { body: providerModel({ upstream_model: 'alpha' }) }],
    route: ['DELETE /routes/77', { status: 204 }],
  }
  for (const [what, [match, answer]] of Object.entries(cases)) {
    await modelsPage({ alpha: { missing_streak: 5, route: what === 'route' ? route({ id: 77 }) : null }, api: { [match]: () => answer } }, async ({ page, dialog, row, sent, button, confirmed, leave, slow, settled }) => {
      const typed = labelled(dialog, '手工模型名称')
      const enable = () => button(what === 'route' ? '取消启用' : '启用')
      const others = () => [button('立即同步'), button('添加手工模型'), button('删除缺失模型'), button('批量清理连续缺失 ≥5 次的模型'), enable()]
      const disabled = async () => Promise.all(others().map(async item => (await item.count()) === 0 || item.isDisabled()))
      await until(async () => assert.deepEqual(await disabled(), [false, false, false, false, false], what))
      if (what === 'sync') await sent(match, () => button('立即同步').click())
      if (what === 'details') await sent(match, () => enable().click())
      if (what === 'route') await confirmed(() => sent(match, () => enable().click()))
      if (what === 'typed') {
        await typed.fill('gamma')
        await sent(match, () => button('添加手工模型').click())
        await typed.fill('')
      }
      assert.deepEqual(await disabled(), [true, true, true, true, true], what)
      await leave(true, 'one')
      await dialog.getByText('alpha', { exact: true }).waitFor()
      assert.deepEqual(await disabled(), [true, true, true, true, true], `${what}, on another page`)
      assert.equal(await row('two').getByRole('button', { name: '同步' }).isDisabled(), false)
      slow.open()
      await settled()
      await until(async () => assert.equal(await button('立即同步').isDisabled(), false))
      assert.equal(await page.getByRole('dialog').count(), 1)
    })
  }
})

test('models cleaned up by a page that was left are gone from the list open now', async () => {
  const gone = providerModel({ id: 41, upstream_model: 'gone', missing_streak: 5 })
  const [cleaning, listing] = [gate(), gate()]
  let models = [gone], slow = false
  const items = [{ ...gone, provider_name: 'one', last_seen_at: null, route_id: null, route_alias: '', groups: [] }]
  const answer = { provider_id: 0, min_missing_streak: 5, preview_token: 'snapshot', model_count: 1, route_count: 0, group_count: 0, membership_count: 0, items }
  await recordPage('Provider', async ({ page, dialog, row, sent, visit, settled }) => {
    await page.getByRole('button', { name: '清理缺失模型' }).click()
    await dialog.getByText('gone', { exact: true }).waitFor()
    await sent('POST /provider-model-cleanup', () => dialog.locator('.modal-footer button').last().click())
    await visit('#/probe')
    await visit()
    slow = true
    await sent('GET /providers/31/models', () => row('one').getByRole('button', { name: '模型' }).click())
    slow = false
    models = []
    await sent('GET /providers/31/models', () => cleaning.open())
    listing.open()
    await dialog.getByText('尚未发现模型').waitFor()
    await settled()
    assert.equal(await dialog.getByText('gone', { exact: true }).count(), 0)
  }, {
    'GET /provider-model-cleanup': () => ({ body: answer }), 'POST /provider-model-cleanup': async () => { await cleaning.passed; return { body: answer } },
    'GET /providers/31/models': async () => { const read = models; if (slow) await listing.passed; return { body: { items: read } } },
  })
})

test('a sync or a typed model that ends after its page was left refreshes the list open now', async () => {
  for (const what of ['sync', 'typed']) {
    await modelsPage({
      api: { 'POST /providers/31/sync': () => ({ body: {} }), 'POST /providers/31/models': () => ({ status: 201, body: {} }) },
    }, async ({ dialog, sent, button, leave, state, slow, settled }) => {
      const typed = labelled(dialog, '手工模型名称')
      if (what === 'sync') await sent('POST /providers/31/sync', () => button('立即同步').click())
      else {
        await typed.fill('gamma')
        await sent('POST /providers/31/models', () => button('添加手工模型').click())
      }
      await leave(true, 'one')
      await dialog.getByText('alpha', { exact: true }).waitFor()
      await typed.fill('draft')
      state.alpha = [...state.alpha, providerModel({ id: 43, upstream_model: 'gamma' })]
      slow.open()
      await dialog.getByText('gamma', { exact: true }).waitFor()
      await settled()
      assert.equal(await typed.inputValue(), 'draft')
    })
  }
})

const modelButtons = dialog => ['立即同步', '添加手工模型', '批量清理连续缺失 ≥5 次的模型', '启用', '删除缺失模型'].map(name => dialog.getByRole('button', { name, exact: true }))
const allDisabled = async (dialog, wanted, what) => {
  for (const button of modelButtons(dialog)) if (await button.count()) await until(async () => assert.equal(await button.first().isDisabled(), wanted, what))
}

test('work on every provider and on the models of one wait for each other, whichever page began it', async () => {
  for (const what of ['sync', 'import']) {
    const [slow, details] = [gate(), gate()]
    let models = [providerModel({ upstream_model: 'alpha', context_window_tokens: 128_000 }), providerModel({ id: 43, upstream_model: 'gone', missing_streak: 5 })]
    await recordPage('Provider', async ({ page, dialog, row, sent, visit, settled }) => {
      const section = name => page.getByRole('navigation', { name: '设置分类' }).getByRole('button', { name }).click()
      const syncAll = page.getByRole('button', { name: '立即同步所有 Provider' })
      await visit('#/settings')
      if (what === 'sync') {
        await section('系统状态')
        await sent('POST /providers/sync-all', () => syncAll.click())
      } else {
        await section('配置导入')
        await page.locator('input[type=file]').setInputFiles({ name: 'config.json', mimeType: 'application/json', buffer: Buffer.from('{}') })
        await sent('POST /config/import/preview', () => page.getByRole('button', { name: '生成差异预览' }).click())
        await sent('POST /config/import/apply', () => page.getByRole('button', { name: '确认并应用' }).click())
      }
      await visit()
      const note = page.getByText('完成后才能操作模型')
      await note.waitFor()
      assert.equal(await row('two').getByRole('button', { name: '同步' }).isDisabled(), true)
      await row('one').getByRole('button', { name: '模型' }).click()
      await dialog.getByText('gone', { exact: true }).waitFor()
      await allDisabled(dialog, true, what)
      models = [providerModel({ upstream_model: 'alpha', context_window_tokens: 512_000 })]
      slow.open()
      await dialog.getByText('512k').waitFor()
      await settled()
      assert.deepEqual([await dialog.getByText('gone', { exact: true }).count(), await note.count()], [0, 0])
      await allDisabled(dialog, false, what)
      // And the other way round.
      await sent('POST /providers/31/models/41/refresh-metadata', () => dialog.getByRole('button', { name: '启用', exact: true }).click())
      await visit('#/settings')
      await section('系统状态')
      await syncAll.waitFor()
      assert.equal(await syncAll.isDisabled(), true)
      details.open()
      await until(async () => assert.equal(await syncAll.isDisabled(), false))
    }, {
      'GET /settings': () => ({ body: SETTINGS }), 'GET /providers/31/models': () => ({ body: { items: models } }),
      'POST /providers/sync-all': async () => { await slow.passed; return { body: {} } },
      'POST /config/import/preview': () => ({ body: { revision: 'r', add: [], modify: [], settings_changes: [], conflicts: [] } }), 'POST /config/import/apply': async () => { await slow.passed; return { body: { ok: true } } },
      'POST /providers/31/models/41/refresh-metadata': async () => { await details.passed; return { body: models[0] } },
    })
  }
})

// Begins a change, opens the models again, and lets the answers arrive: the list asked for before the
// change was stored (`early`: at once, `first` or `last`), and the one read after it.
test('the models show what a write did, whatever list arrives after it', async () => {
  const doomed = route({ id: 77, route_alias: 'doomed' })
  const before = () => ({
    alpha: providerModel({ id: 41, upstream_model: 'alpha', context_window_tokens: 128_000 }),
    beta: providerModel({ id: 42, upstream_model: 'beta', route: doomed }),
    gone: providerModel({ id: 43, upstream_model: 'gone', missing_streak: 5 }),
  })
  const reported = { ...before().gone, provider_name: 'one', last_seen_at: null, route_id: null, route_alias: '', groups: [] }
  const removed = { provider_id: 0, min_missing_streak: 5, preview_token: 'snapshot', model_count: 1, route_count: 0, group_count: 0, membership_count: 0, items: [reported] }
  const writes = {
    disable: { match: 'DELETE /routes/77', begin: t => t.confirmed(() => t.model('beta').getByRole('button', { name: '取消启用' }).click()), after: { beta: { route: null } } },
    route: { match: 'DELETE /routes/77', from: '#/routes', begin: t => t.confirmed(() => t.row('doomed').getByRole('button', { name: '删除' }).click()), after: { beta: { route: null } } },
    delete: { match: 'DELETE /providers/31/models/43', begin: t => t.confirmed(() => t.model('gone').getByRole('button', { name: '删除缺失模型' }).click()), after: { gone: null } },
    cleanup: { match: 'POST /provider-model-cleanup', from: '#/providers', begin: async t => { await t.page.getByRole('button', { name: '清理缺失模型' }).click(); await t.dialog.getByRole('button', { name: '确认清理 1 个模型' }).click() }, after: { gone: null } },
    enable: {
      match: 'POST /routes', after: { alpha: { route: route({ id: 78, route_alias: 'made' }) } }, unsure: ['alpha'],
      begin: async t => {
        await t.sent('POST /providers/31/models/41/refresh-metadata', () => t.model('alpha').getByRole('button', { name: '启用' }).click())
        await t.page.getByRole('dialog', { name: /^启用模型/ }).getByRole('button', { name: '创建 Route' }).click()
      },
    },
    // Of the next ones, the answer does not tell what they did to the models.
    sync: { match: 'POST /providers/31/sync', begin: t => t.dialog.getByRole('button', { name: '立即同步' }).click(), after: { alpha: { context_window_tokens: 256_000 }, gone: null }, unsure: ['alpha', 'beta', 'gone'] },
    typed: { match: 'POST /providers/31/models', begin: async t => { await labelled(t.dialog, '手工模型名称').fill('alpha'); await t.dialog.getByRole('button', { name: '添加手工模型' }).click() }, after: { alpha: { source: 'manual' } }, unsure: ['alpha', 'beta', 'gone'] },
  }
  for (const [what, { match, from, begin, after, unsure = [] }] of Object.entries(writes)) {
    for (const [order, fails] of [['early', true], ['first', true], ['last', true], ['last', false]]) {
      const slow = gate(), waiting = []
      let models = before(), holding = false
      const write = async () => {
        await slow.passed
        for (const [name, values] of Object.entries(after)) models = { ...models, [name]: values && { ...models[name], ...values } }
        return { enable: { status: 201, body: models.alpha.route }, cleanup: { body: removed }, sync: { body: {} }, typed: { status: 201, body: {} } }[what] ?? { status: 204 }
      }
      const items = () => Object.values(models).filter(Boolean)
      await recordPage('Provider', async t => {
        const { page, dialog, row, sent, visit, settled } = t
        const model = name => dialog.getByRole('row').filter({ has: page.locator('code').getByText(name, { exact: true }) })
        const confirmed = action => { page.once('dialog', prompt => prompt.accept()); return action() }
        const open = () => row('one').getByRole('button', { name: '模型' }).click()
        if (from) await visit(from)
        else {
          await open()
          await model('gone').waitFor()
        }
        const routeRow = text => page.locator('main tbody tr').filter({ hasText: text })
        await sent(match, () => begin({ page, dialog, model, confirmed, sent, row: from === '#/routes' ? routeRow : row }))
        await visit('#/probe')
        await visit()
        holding = true
        await sent('GET /providers/31/models', open)
        const label = `${what}, ${order}, ${fails ? 'then nothing' : 'then the new list'}`
        if (order === 'early') {
          waiting[0]()
          await model('gone').waitFor()
        }
        await sent('GET /providers/31/models', () => slow.open())
        const late = () => waiting[1](fails ? failure : undefined)
        if (order === 'last') late()
        else if (order === 'first') waiting[0]()
        await page.waitForTimeout(60)
        if (order === 'last') waiting[0]()
        else late()
        await model('beta').waitFor()
        await settled()
        const finished = async () => {
          const texts = { alpha: after.alpha?.route ? 'made' : after.alpha ? '256k' : '128k', beta: after.beta ? '启用' : 'doomed', gone: '连续缺失 5 次' }
          for (const [name, text] of Object.entries(texts)) {
            if (after[name] === null) await until(async () => assert.equal(await model(name).count(), 0, `${label}: ${name}`))
            else if (what !== 'typed') await until(async () => assert.ok((await model(name).textContent()).includes(text), `${label}: ${name}`))
          }
          if (after.beta) assert.equal(await dialog.getByText('doomed').count(), 0, label)
          for (const button of await dialog.locator('.model-actions button').all()) await until(async () => assert.equal(await button.isDisabled(), false, label))
        }
        if (fails) {
          // Nothing can be done from a row that may show an old state, until it is read.
          assert.equal(await dialog.getByRole('alert').textContent(), 'synthetic failure', label)
          for (const name of ['alpha', 'beta', 'gone']) {
            for (const button of await model(name).locator('.model-actions button').all()) assert.equal(await button.isDisabled(), unsure.includes(name), `${label}: ${name}`)
          }
          holding = false
          if (!unsure.length) await finished() // without reading again
          await dialog.getByRole('button', { name: '重新读取' }).click()
        }
        await finished()
      }, {
        'GET /providers/31/models': async () => {
          const body = { items: items() }
          return holding ? new Promise(done => waiting.push(answer => done(answer ?? { body }))) : { body }
        },
        'GET /provider-model-cleanup': () => ({ body: removed }), 'GET /routes': () => ({ body: { items: items().map(item => item.route).filter(Boolean) } }),
        'GET /route-health': () => ({ body: { items: [], alerts: [] } }), 'GET /routes/77/references': () => ({ body: { affected_groups: [] } }),
        'POST /providers/31/models/41/refresh-metadata': () => ({ body: models.alpha }), [match]: write,
      })
    }
  }
})

test('a change to the models that fails after its page was left is told by the one open then', async () => {
  for (const answer of [failure, { status: 400, body: { error: 'synthetic refusal' } }]) {
    await modelsPage({ api: { 'POST /providers/31/models': () => answer } }, async ({ dialog, page, sent, button, slow, visit, settled }) => {
      await labelled(dialog, '手工模型名称').fill('gamma')
      await sent('POST /providers/31/models', () => button('添加手工模型').click())
      await visit('#/probe')
      await visit()
      slow.open()
      await page.getByText(/^手工模型「gamma」添加失败：synthetic/).waitFor()
      await settled()
    })
  }
})

test('nothing else is done to the models until those left by a cleanup are listed', async () => {
  const listing = gate()
  const [alpha, gone] = [providerModel({ upstream_model: 'alpha' }), providerModel({ id: 43, upstream_model: 'gone', missing_streak: 5 })]
  const answer = { provider_id: 31, min_missing_streak: 5, preview_token: 'snapshot', model_count: 1, route_count: 0, group_count: 0, membership_count: 0, items: [{ ...gone, provider_name: 'one', last_seen_at: null, route_id: null, route_alias: '', groups: [] }] }
  let cleaned = false
  await recordPage('Provider', async ({ dialog, row, sent, settled }) => {
    await row('one').getByRole('button', { name: '模型' }).click()
    await dialog.getByText('gone', { exact: true }).waitFor()
    await dialog.getByRole('button', { name: '批量清理连续缺失 ≥5 次的模型' }).click()
    await sent('GET /providers/31/models', () => sent('POST /provider-model-cleanup', () => dialog.getByRole('button', { name: '确认清理 1 个模型' }).click()))
    const typed = labelled(dialog, '手工模型名称')
    await typed.fill('gamma')
    await typed.press('Enter') // a write would be unexpected here
    await allDisabled(dialog, true)
    listing.open()
    await dialog.getByText('alpha', { exact: true }).waitFor()
    await settled()
    assert.equal(await dialog.getByText('gone', { exact: true }).count(), 0)
    assert.equal(await typed.inputValue(), 'gamma')
    await allDisabled(dialog, false)
  }, {
    'GET /provider-model-cleanup': () => ({ body: answer }), 'POST /provider-model-cleanup': () => { cleaned = true; return { body: answer } },
    'GET /providers/31/models': async () => { if (!cleaned) return { body: { items: [alpha, gone] } }; await listing.passed; return { body: { items: [alpha] } } },
  })
})

test('a route deleted on the Routes page and the models of its provider wait for each other', async () => {
  const [erasing, details] = [gate(), gate()]
  const [doomed, kept] = [route({ id: 77, route_alias: 'doomed' }), route({ id: 78, route_alias: 'kept' })]
  let routes = [doomed, kept]
  await recordPage('Provider', async ({ page, server, dialog, row, sent, visit, settled }) => {
    const alias = name => page.locator('main tbody tr').filter({ hasText: name }).getByRole('button', { name: '删除' })
    server.rows = server.rows.map(item => item.id === 31 ? { ...item, model_count: 3, route_count: 2 } : item)
    await visit('#/routes')
    page.once('dialog', prompt => prompt.accept())
    await sent('DELETE /routes/77', () => alias('doomed').click())
    await visit()
    await row('one').getByText('3 / 2').waitFor()
    await row('one').getByRole('button', { name: '模型' }).click()
    await dialog.getByText('doomed').waitFor()
    await allDisabled(dialog, true)
    server.rows = server.rows.map(item => item.id === 31 ? { ...item, route_count: 1 } : item)
    routes = [kept]
    erasing.open()
    await dialog.getByText('doomed').waitFor({ state: 'detached' })
    await row('one').getByText('3 / 1').waitFor()
    await settled()
    await allDisabled(dialog, false)
    // And the other way round.
    await sent('POST /providers/31/models/41/refresh-metadata', () => dialog.getByRole('button', { name: '启用', exact: true }).first().click())
    await visit('#/routes')
    await alias('kept').waitFor()
    assert.equal(await alias('kept').isDisabled(), true)
    details.open()
    await until(async () => assert.equal(await alias('kept').isDisabled(), false))
  }, {
    'GET /routes': () => ({ body: { items: routes } }), 'GET /route-health': () => ({ body: { items: [], alerts: [] } }), 'GET /routes/77/references': () => ({ body: { affected_groups: [] } }),
    'DELETE /routes/77': async () => { await erasing.passed; return { status: 204 } },
    'GET /providers/31/models': () => ({ body: { items: [providerModel({ upstream_model: 'alpha', route: routes.find(item => item.id === 77) ?? null }), providerModel({ id: 42, upstream_model: 'beta', route: kept })] } }),
    'POST /providers/31/models/41/refresh-metadata': async () => { await details.passed; return { body: providerModel({ upstream_model: 'alpha' }) } },
  })
})

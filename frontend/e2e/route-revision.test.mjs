// Exercise both delete controls against the revision that was actually confirmed.
import assert from 'node:assert/strict'
import { after, before, test } from 'node:test'
import { NOW, list, provider, providerModel, route } from './admin.fixture.mjs'
import { labelled, launch, sentBy, withConsole } from './harness.mjs'

let browser
before(async () => { browser = await launch() })
after(() => browser?.close())

const stale = route({ revision: 'old-view', route_alias: 'before' })
const latest = route({ revision: 'new-view', route_alias: 'after' })
const conflict = { status: 409, body: { error: { code: 'config_conflict', message: 'changed' } } }
const cut = { stream: res => { res.writeHead(200, { 'Content-Type': 'application/json' }); res.end('{"id":') } }
const unavailable = { status: 503, body: { error: 'list unavailable' } }

async function run(hash, handlers, body) {
  await withConsole(browser, { hash, now: NOW, routes: {
    'GET /routes': list(stale), 'GET /route-health': list(),
    'GET /providers': list(provider()), 'GET /providers/31/models': list(providerModel({ route: stale })),
    'GET /routes/21/references': () => ({ body: { affected_groups: [] } }),
    ...handlers,
  } }, async ({ page, requests, settled }) => {
    const button = name => page.getByRole('button', { name, exact: true })
    const sent = (match, action) => sentBy(requests, match, action)
    const models = page.getByRole('dialog', { name: /已发现模型/ })
    const showModels = async () => {
      await button('模型').click()
      await models.getByText('before', { exact: true }).waitFor()
    }
    const confirm = async (name, alias) => {
      const ask = page.waitForEvent('dialog').then(async prompt => {
        const text = prompt.message()
        await prompt.accept()
        assert.ok(text.includes('「' + alias + '」'))
      })
      const req = await sent('DELETE /routes/21', () => button(name).click())
      await ask
      return req
    }
    await body({ page, requests, settled, button, sent, models, showModels, confirm })
  })
}

for (const [reason, reply] of [['stale version', conflict], ['truncated success', cut], ['gateway error', unavailable]]) {
  test('a route edit with ' + reason + ' invalidates an open model dialog until it is reread', async () => {
    let release
    const saving = new Promise(done => { release = done })
    let listing = list(providerModel({ route: stale }))
    await run('#/routes', {
      'PATCH /routes/21': async () => { await saving; return reply },
      'GET /providers/31/models': () => listing(),
      'DELETE /routes/21': () => ({ status: 204 }),
    }, async ({ page, requests, settled, button, sent, models, showModels, confirm }) => {
      try {
        await button('编辑').click()
        const editor = page.getByRole('dialog')
        await labelled(editor, 'Route 别名').fill('new draft')
        await sent('PATCH /routes/21', () => button('保存 Route').click())
        await editor.getByRole('button', { name: '取消' }).last().click()
        await page.evaluate(() => { window.location.hash = '#/providers' })
        await showModels()
        listing = () => unavailable
        release()
        await settled()
        assert.equal(await button('取消启用').isDisabled(), true)
        assert.equal(await models.locator('a[href*="/routes"]').count(), 0)
        assert.equal(requests.filter(r => r.path === '/providers/31/models').length, 2)
        listing = list(providerModel({ route: latest }))
        await models.getByRole('button', { name: '重新读取' }).click()
        await models.getByText('after', { exact: true }).waitFor()
        listing = list(providerModel())
        const req = await confirm('取消启用', 'after')
        assert.equal(req.headers['x-config-revision'], latest.revision)
        assert.equal(req.query.provider_model_id, '41')
      } finally { release() }
    })
  })
}

test('missing version never falls back to an unguarded DELETE', async () => {
  await run('#/routes', {
    'GET /routes': list(route({ revision: undefined })),
    'GET /routes/21/references': () => ({ body: { affected_groups: [] } }),
  }, async ({ page, requests, button, settled }) => {
    page.once('dialog', prompt => prompt.accept())
    await button('删除').click()
    await page.getByText(/缺少 Route 版本/).waitFor()
    await settled()
    assert.equal(requests.some(request => request.method === 'DELETE'), false)
  })
})

for (const viaModels of [true, false]) {
  test('a concurrent rename refuses deletion from ' + (viaModels ? 'the model dialog' : 'Routes') + ' and requires a fresh confirmation', async () => {
    let current = stale
    const name = viaModels ? '取消启用' : '删除'
    await run(viaModels ? '#/providers' : '#/routes', {
      'GET /routes': () => current ? list(current)() : list()(),
      'GET /providers/31/models': () => list(providerModel({ route: current }))(),
      'DELETE /routes/21': () => {
        if (current === stale) { current = latest; return conflict }
        current = null
        return { status: 204 }
      },
    }, async ({ page, models, showModels, confirm, settled, requests }) => {
      if (viaModels) await showModels()
      const first = await confirm(name, 'before')
      await settled()
      assert.equal(first.headers['x-config-revision'], stale.revision)
      assert.equal(requests.filter(x => x.method === 'DELETE').length, 1)
      await (viaModels ? models : page.locator('main tbody')).getByText('after', { exact: true }).waitFor()
      const next = await confirm(name, 'after')
      assert.equal(next.headers['x-config-revision'], latest.revision)
    })
  })
}

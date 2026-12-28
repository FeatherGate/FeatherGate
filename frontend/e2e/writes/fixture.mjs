import assert from 'node:assert/strict'
import { after, before } from 'node:test'
import { group, health, key, list, NOW, provider, providerModel, route } from '../admin.fixture.mjs'
import { clearedCookies, labelled, launch, sentBy, sessionCookies, until, withConsole } from '../harness.mjs'

let browser
before(async () => { browser = await launch() })
after(() => browser?.close())

export const withWriteConsole = (options, body) => withConsole(browser, options, body)

export const conflict = { status: 409, body: { error: { message: 'Configuration changed. Reload before saving.', type: 'conflict_error', code: 'config_conflict' } } }
export const failure = { status: 500, body: { error: 'synthetic failure' } }
export const CUT_OFF = { stream: res => { res.writeHead(200, { 'Content-Type': 'application/json' }); res.end('{"revision":') } }
export const SETTINGS = { revision: 's-1', timeouts: { connect: 8, failover_after: 90, max_duration: 0, stream_idle: 240, request_body: 100 }, retention: { metadata_days: 180 }, allow_private_upstreams: false }

export function gate() {
  let open
  const passed = new Promise(done => { open = done })
  return { passed, open }
}

export const SESSION = {
  'POST /auth/logout': () => ({ status: 204, headers: { 'Set-Cookie': clearedCookies } }),
  'POST /auth/login': () => ({ body: { username: 'tester', must_change_password: false }, headers: { 'Set-Cookie': sessionCookies } }),
}

export async function signInAgain(page, sent) {
  await sent('POST /auth/logout', () => page.getByRole('button', { name: '退出' }).click())
  await sent('POST /auth/login', async () => {
    await page.locator('input[autocomplete=username]').fill('tester')
    await page.locator('input[type=password]').fill('synthetic')
    await page.locator('input[type=password]').press('Enter')
  })
  await page.getByRole('navigation', { name: '主导航' }).waitFor()
}

const members = [route(), route({ id: 22, route_alias: 'route-beta' })]
export const pages = {
  Route: {
    path: '/routes', make: route, ids: [21, 22], name: 'route_alias', flag: 'enabled', fields: ['Route 别名', '启用 Route'], save: '保存 Route',
    api: { 'GET /route-health': () => ({ body: { items: [health()], alerts: [] } }) },
  },
  Provider: { path: '/providers', make: provider, ids: [31, 32], name: 'name', flag: 'auto_sync', fields: ['名称', '每日 04:00'], save: '保存并探测', create: '添加 Provider', rereads: true, answer: saved => ({ provider: saved, models: [], sync_error: '' }), api: { 'GET /routes': list() } },
  Group: {
    path: '/model-groups', hash: '#/groups', make: values => group({ routes: members, ...values }), ids: [51, 52], name: 'name', flag: 'enabled', fields: ['公开 model ID', '启用此组'],
    save: '保存 Model Group', create: '创建 Model Group', api: { 'GET /routes': list(...members) },
  },
  Key: {
    path: '/keys', make: key, ids: [11, 12], name: 'name', flag: 'enabled', fields: ['名称', '启用'], save: '保存设置', create: '生成 API Key', answer: saved => ({ key: saved, secret: 'sk-gw-abcdef-synthetic-wxyz' }),
    api: { 'GET /routes': list(), 'GET /model-groups': list(), 'GET /keys/reasoning-models': list() },
  },
}

// Opens a page with the records "one" and "two". `server` holds the stored rows and what to do with
// the next answers: `reads`, `others` (what else the page reads) and `writes` are awaited before
// answering, `answers` after a write was stored; `readFails`, `othersFail` and `writeFails` refuse.
export async function recordPage(kind, body, api = {}) {
  const { path, hash = `#${path}`, make, ids, name, flag, fields, save, create, rereads, answer = saved => saved, api: others } = pages[kind]
  const server = { rows: ids.map((id, index) => make({ id, revision: `${id}-1`, [name]: ['one', 'two'][index] })), reads: null, others: null, writes: null, answers: null, readFails: false, othersFail: false, writeFails: false }
  const store = (id, values) => {
    server.rows = server.rows.map(row => row.id === id ? { ...row, ...values, revision: `${id}-${Number(row.revision.split('-')[1]) + 1}` } : row)
    return server.rows.find(row => row.id === id)
  }
  const patch = id => async ({ body: { revision, route_ids, ...values } }) => {
    const { writes, answers, writeFails } = server
    await writes?.passed
    if (writeFails) return failure
    if (server.rows.find(row => row.id === id).revision !== revision) return conflict
    const saved = store(id, { ...values, ...(route_ids && { routes: route_ids.map(member => members.find(item => item.id === member)) }) })
    await answers?.passed
    return { body: saved }
  }
  const other = handler => async request => {
    const { others, othersFail } = server
    await others?.passed
    return othersFail ? failure : handler(request)
  }
  const post = async ({ body: { route_ids, api_key, ...values } }) => {
    const { writes, answers, writeFails } = server
    await writes?.passed
    if (writeFails) return failure
    const saved = make({ id: 99, revision: '99-1', ...values, ...(route_ids && { routes: [] }) })
    server.rows = [...server.rows, saved]
    await answers?.passed
    // A provider is read again after its models were discovered.
    return { status: 201, body: answer(server.created ?? (rereads && server.rows.find(row => row.id === 99) || saved)) }
  }
  const confirmed = (id, apply) => async ({ headers }) => {
    const { writes, answers, writeFails } = server
    await writes?.passed
    if (writeFails) return failure
    const revision = headers['x-config-revision']
    if (!revision || server.rows.find(row => row.id === id)?.revision !== revision) return conflict
    const result = apply()
    await answers?.passed
    return result
  }
  const actions = {}
  for (const id of [...ids, 99]) {
    actions[`PATCH ${path}/${id}`] = patch(id)
    actions[`DELETE ${path}/${id}`] = confirmed(id, () => {
      server.rows = server.rows.filter(row => row.id !== id)
      return { status: 204 }
    })
    if (kind === 'Key') actions[`POST /keys/${id}/rotate`] = confirmed(id, () => ({
      body: { key: store(id, { last4: 'abcd' }), secret: 'sk-gw-abcdef-rotated-abcd' },
    }))
  }
  await withWriteConsole({
    hash, now: NOW, routes: {
      ...Object.fromEntries(Object.entries(others).map(([match, handler]) => [match, other(handler)])),
      ...(create && { [`POST ${path}`]: post }), ...actions,
      [`GET ${path}`]: async () => {
        const { rows, reads, readFails } = server
        await reads?.passed
        return readFails ? failure : { body: { items: rows } }
      }, ...api,
    },
  }, async ({ page, requests, settled }) => {
    const dialog = page.getByRole('dialog')
    const row = text => page.locator('main tbody tr, .group-card').filter({ has: page.locator('strong, h2').getByText(text, { exact: true }) })
    const [nameField, flagField] = fields.map(label => labelled(dialog, label))
    await row('one').waitFor()
    await body({
      page, dialog, server, store, row, nameField, flagField, ids, name, flag, settled, requests,
      edit: text => row(text).getByRole('button', { name: '编辑' }),
      sent: (match, action) => sentBy(requests, match, action),
      add: async text => {
        await page.getByRole('button', { name: create, exact: true }).click()
        await nameField.fill(text)
        if (kind !== 'Provider') return
        await labelled(dialog, 'Base URL').fill('https://new.invalid/v1')
        await labelled(dialog, 'API Key').fill('synthetic')
      },
      submitNew: () => sentBy(requests, `POST ${path}`, () => dialog.locator('.modal-footer .button--primary').click()),
      submit: async id => (await sentBy(requests, `PATCH ${path}/${id}`, () => dialog.getByRole('button', { name: save }).click())).body,
      erase: async (id, text) => {
        page.once('dialog', prompt => prompt.accept())
        await sentBy(requests, `DELETE ${path}/${id}`, () => row(text).getByRole('button', { name: '删除' }).click())
      },
      visit: to => page.evaluate(to => { window.location.hash = to }, to ?? hash),
      cancel: () => dialog.getByRole('button', { name: '取消' }).last().click(),
      closed: () => until(async () => assert.equal(await dialog.count(), 0)),
      pageError: page.locator('.page-error > .form-error'),
    })
  })
}

// Opens the models of a provider, acts, and turns to another list of models before the answer.
// `leave` goes there: over another page, or within the same one.
export async function modelsPage({ others = {}, alpha = {}, beta = providerModel({ id: 42, provider_id: 32, upstream_model: 'beta' }), api = {} }, body) {
  const state = { alpha: [providerModel({ upstream_model: 'alpha', ...alpha })], beta: [beta], fails: false }
  const slow = gate()
  const wait = answer => async request => { await slow.passed; return answer(request) }
  const models = name => () => state.fails ? failure : { body: { items: state[name] } }
  await recordPage('Provider', async t => {
    const open = text => t.row(text).getByRole('button', { name: '模型' }).click()
    await t.visit('#/probe')
    await t.visit()
    await open('one')
    await t.dialog.getByText('alpha', { exact: true }).waitFor()
    const button = name => t.dialog.getByRole('button', { name, exact: true })
    await body({
      ...t, state, slow, button, open,
      confirmed: action => { t.page.once('dialog', prompt => prompt.accept()); return action() },
      leave: async (over, text) => {
        if (over) {
          await t.page.goBack()
          await t.visit()
        } else await button('关闭').first().click()
        await open(text)
      },
    })
  }, { 'GET /providers/31/models': models('alpha'), 'GET /providers/32/models': models('beta'), ...others, ...Object.fromEntries(Object.entries(api).map(([match, answer]) => [match, wait(answer)])) })
}

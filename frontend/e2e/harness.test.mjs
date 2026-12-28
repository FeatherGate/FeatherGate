// The harness must notice what the gateway would refuse.
import assert from 'node:assert/strict'
import { after, before, test } from 'node:test'
import { NOW } from './admin.fixture.mjs'
import { launch, sentBy, withConsole } from './harness.mjs'

let browser
before(async () => { browser = await launch() })
after(() => browser?.close())

test('writes need the session, both halves of the CSRF check and an expectation', async () => {
  const token = { 'X-CSRF-Token': 'synthetic-csrf' }
  const write = (init, prepare) => withConsole(browser, { hash: '#/probe', now: NOW, routes: { 'POST /x': () => ({ status: 204 }) } }, async ({ page, requests, context }) => {
    await prepare?.(context)
    await sentBy(requests, 'POST /x', () => page.evaluate(options => fetch('/admin/api/x', { method: 'POST', ...options }).then(() => {}), init))
    return page
  })
  await write({ headers: token })
  await assert.rejects(write({}), /POST \/x without the CSRF token/)
  await assert.rejects(write({ headers: { 'X-CSRF-Token': 'other' } }), /POST \/x without the CSRF token/)
  await assert.rejects(write({ headers: token, credentials: 'omit' }), /POST \/x without the session cookie/)
  await assert.rejects(write({ headers: token }, context => context.clearCookies({ name: 'gw_admin_csrf' })), /POST \/x without the CSRF cookie/)
  await assert.rejects(withConsole(browser, { hash: '#/probe', now: NOW, routes: { 'POST /x': () => ({ status: 204 }) } }, ({ page }) => page.evaluate(headers => fetch('/admin/api/x', { method: 'POST', headers }).then(() => {}), token)), /unexpected write: POST \/x/)
})

test('a session request without the cookie may only be told to sign in', async () => {
  const open = routes => withConsole(browser, { hash: '#/probe', now: NOW, signedIn: false, routes }, () => {})
  await open({ 'GET /auth/session': () => ({ status: 401, body: { error: 'authentication required' } }) })
  await assert.rejects(open({}), /GET \/auth\/session without the session cookie/)
})

import assert from 'node:assert/strict'
import { after, before, test } from 'node:test'
import { key, list, NOW } from './admin.fixture.mjs'
import { clearedCookies, labelled, launch, sentBy, sessionCookies, until, withConsole } from './harness.mjs'

let browser
before(async () => { browser = await launch() })
after(() => browser?.close())

const expired = { status: 401, body: { error: 'session expired' } }
const secret = 'sk-gw-abcdef-synthetic-wxyz'

for (const [stage, response] of [
  ['draft', expired],
  ['one-time key', expired],
  ['CSRF token after a late success', { body: { items: [] } }],
]) {
  test(`a previous session's response leaves the new ${stage} intact`, async () => {
    const first = Promise.withResolvers()
    const late = Promise.withResolvers()
    let signedInAgain = false
    let expireAgain = false
    const routes = {
      'GET /keys': () => signedInAgain ? { body: { items: [key()] } } : first.promise,
      'GET /routes': () => signedInAgain ? { body: { items: [] } } : late.promise,
      'GET /model-groups': list(),
      'GET /keys/reasoning-models': list(),
      'GET /system/status': () => expireAgain ? expired : { body: {} },
      'POST /auth/login': () => {
        signedInAgain = true
        return { headers: { 'Set-Cookie': sessionCookies }, body: { username: 'tester', must_change_password: false } }
      },
      'POST /keys': () => ({ status: 201, body: { key: key(), secret } }),
      'POST /auth/logout': () => ({ status: 204, headers: { 'Set-Cookie': clearedCookies } }),
    }
    await withConsole(browser, { hash: '#/keys', now: NOW, timers: 'manual', routes }, async ({ page, requests, settled }) => {
      const signIn = async () => {
        await page.getByLabel('管理员密码', { exact: true }).fill('synthetic')
        await sentBy(requests, 'POST /auth/login', () => page.getByRole('button', { name: '进入控制台' }).click())
        await page.getByRole('cell', { name: /alice/ }).waitFor()
      }
      const release = async () => {
        late.resolve({ ...response, headers: { 'X-CSRF-Token': 'previous-session' } })
        await settled()
        assert.equal(await page.locator('.login-card').count(), 0)
      }
      // Both requests must belong to the first login, even when the server reads them out of order.
      await until(() => {
        for (const path of ['/keys', '/routes']) assert.ok(requests.some(request => request.path === path))
      })
      first.resolve(expired)
      await signIn()
      await page.getByRole('button', { name: '生成 API Key' }).click()
      const name = labelled(page.getByRole('dialog'), '名称')
      await name.fill('alice')
      if (stage !== 'one-time key') {
        await release()
        assert.equal(await name.inputValue(), 'alice')
      }
      const create = await sentBy(requests, 'POST /keys', () => page.getByRole('button', { name: '生成 Key' }).click())
      assert.equal(create.headers['x-csrf-token'], 'synthetic-csrf')
      const shown = page.locator('.secret-once code')
      await shown.waitFor()
      if (stage === 'one-time key') {
        await release()
        assert.deepEqual(await shown.allTextContents(), [secret])
        await page.getByRole('button', { name: '我已安全保存' }).click()
        const logout = await sentBy(requests, 'POST /auth/logout', () => page.getByRole('button', { name: '退出' }).click())
        assert.equal(logout.headers['x-csrf-token'], 'synthetic-csrf')
        await page.getByLabel('管理员密码', { exact: true }).waitFor()
      } else {
        // A 401 from the current session must still discard an unacknowledged secret.
        expireAgain = true
        await page.clock.runFor(60_000)
        await page.getByLabel('管理员密码', { exact: true }).waitFor()
        expireAgain = false
        await signIn()
        assert.equal(await shown.count(), 0)
      }
    })
  })
}

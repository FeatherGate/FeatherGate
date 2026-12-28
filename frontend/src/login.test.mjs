import assert from 'node:assert/strict'
import test from 'node:test'
import * as vue from 'vue'
import { setup } from './test/setup.mjs'

function find(node, type, autocomplete) {
  if ((node.type === type || node.type?.file === type) && (!autocomplete || node.props?.autocomplete === autocomplete)) return node
  if (Array.isArray(node.children)) {
    for (const child of node.children) {
      const match = find(child, type, autocomplete)
      if (match) return match
    }
  }
}

for (const username of ['admin', 'ops', 'OpsTeam.A']) {
  test(`login submits ${username} unchanged and uses the server's session`, async () => {
    let request, event, session
    const user = { username, must_change_password: true }
    const render = await setup('./pages/LoginPage.vue', async (path, init) => {
      request = { path, method: init.method, body: JSON.parse(init.body) }
      return username === 'ops' ? user : { authenticated: true, user }
    }, (name, payload) => { event = name; session = payload })

    const form = () => find(render({}, []), 'form')
    const input = find(form(), 'input', 'username')
    assert.equal(input.props.disabled, undefined)
    find(form(), 'input', 'current-password').props['onUpdate:modelValue']('fixture')
    if (username !== 'admin') {
      input.props['onUpdate:modelValue']('')
      assert.equal(find(form(), 'button').props.disabled, true)
      input.props['onUpdate:modelValue'](username)
    }
    assert.equal(find(form(), 'button').props.disabled, false)
    await form().props.onSubmit({ preventDefault() {} })
    assert.deepEqual(request, { path: '/auth/login', method: 'POST', body: { username, password: 'fixture' } })
    assert.equal(event, 'authenticated')
    assert.equal(session.user.username, username)
    assert.equal(session.user.must_change_password, true)
  })
}

test('the app uses only the authenticated session identity', async () => {
  const app = await setup('./App.vue')
  const user = { username: 'OpsTeam.A', must_change_password: false }
  app.authenticated({ authenticated: true, user })
  assert.equal(app.user.value.username, user.username)
  app.authenticated({ authenticated: true })
  assert.equal(app.user.value, null)
  app.authenticated({ authenticated: false, user })
  assert.equal(app.user.value, null)
})

test('a late logout failure cannot sign out a new login with the same username', async () => {
  const pending = Promise.withResolvers()
  const app = await setup('./App.vue', () => pending.promise)
  const signIn = () => app.authenticated({ authenticated: true, user: { username: 'tester', must_change_password: false } })
  signIn()
  const logout = app.logout()
  app.unauthenticated()
  signIn()
  assert.equal(app.loggingOut.value, false)
  pending.reject(Object.assign(new Error('session expired'), { status: 401 }))
  await logout
  assert.equal(app.user.value?.username, 'tester')
})

for (const changes of [
  { new_username: 'Admin' },
  { new_password: 'synthetic-new' },
  { new_username: 'Ops_1.Team-A', new_password: 'synthetic-new' },
]) {
  test(`account settings submit only changed fields: ${Object.keys(changes).join(', ')}`, async () => {
    const app = await setup('./App.vue')
    app.authenticated({ authenticated: true, user: { username: 'admin', must_change_password: true } })
    app.openAccountSettings()
    app.readHash()
    const props = app.activePageProps.value
    assert.equal(props.section, 'account')
    assert.equal(props.username, 'admin')
    const username = changes.new_username ?? props.username
    const mustChange = !changes.new_password
    let request
    const page = await setup('./pages/SettingsPage.vue', async (path, init) => {
      request = { path, method: init.method, body: JSON.parse(init.body) }
      return { ok: true, username, must_change_password: mustChange, all_sessions_revoked: true }
    }, (name, value) => {
      assert.equal(name, 'credentialsChanged')
      props.onCredentialsChanged(value)
    }, props, false)
    assert.equal(page.credentials.username, props.username)
    Object.assign(page.credentials, {
      username, current_password: 'synthetic-old',
      new_password: changes.new_password ?? '', confirm_password: changes.new_password ?? '',
    })
    await page.changeCredentials()
    assert.deepEqual(request, {
      path: '/auth/change-credentials', method: 'POST', body: { current_password: 'synthetic-old', ...changes },
    })
    for (const field of ['current_password', 'new_password', 'confirm_password']) assert.equal(page.credentials[field], '')
    assert.equal(app.user.value, null)
    assert.equal(app.updatedUsername.value, username)
    const login = await setup('./pages/LoginPage.vue', undefined, undefined, { updatedUsername: app.updatedUsername.value })
    assert.equal(login.username.value, username)
    assert.equal(login.password.value, '')
    app.authenticated({ authenticated: true, user: { username, must_change_password: mustChange } })
    assert.equal(app.user.value.must_change_password, mustChange)
    assert.equal(app.updatedUsername.value, '')
  })
}

test('the account form permits a rename without a new password', async () => {
  let request, event
  const render = await setup('./pages/SettingsPage.vue', async (path, init) => {
    request = JSON.parse(init.body)
    return { ok: true, username: request.new_username, must_change_password: true, all_sessions_revoked: true }
  }, (...args) => { event = args }, { username: 'admin', section: 'account' })
  const account = find(render({}, []), './features/settings/AccountSection.vue')
  let submission
  const renderAccount = await setup(account.type.file, undefined, (name) => {
    assert.equal(name, 'save')
    submission = account.props.onSave()
  }, account.props)
  const form = find(renderAccount({}, []), 'form')
  find(form, 'input', 'username').props['onUpdate:modelValue']('OpsTeam')
  find(form, 'input', 'current-password').props['onUpdate:modelValue']('synthetic-old')
  assert.equal(find(form, 'input', 'new-password').props.required, undefined)
  form.props.onSubmit({ preventDefault() {} })
  await submission
  assert.deepEqual(request, { current_password: 'synthetic-old', new_username: 'OpsTeam' })
  assert.deepEqual(event, ['credentialsChanged', 'OpsTeam'])
})

test('account settings reject invalid changes before submitting and surface server errors', async () => {
  let calls = 0, events = 0
  const props = vue.reactive({ username: 'admin', section: 'account' })
  const page = await setup('./pages/SettingsPage.vue', async () => {
    calls++
    throw Error('current password is incorrect')
  }, () => { events++ }, props, false)
  for (const changes of [
    {},
    ...['', ' admin', 'admin ', '.admin', '管理员', 'a'.repeat(65)].map(username => ({ username })),
    { username: 'operator', current_password: '' },
    { username: 'operator', confirm_password: 'synthetic-new' },
    { new_password: 'synthetic-new', confirm_password: 'synthetic-other' },
    { new_password: 'synthetic-old', confirm_password: 'synthetic-old' },
    { new_password: 'too-short', confirm_password: 'too-short' },
  ]) {
    page.resetCredentials()
    Object.assign(page.credentials, { current_password: 'synthetic-old', ...changes })
    await page.changeCredentials()
    assert.ok(page.errors.account)
    assert.equal(calls, 0)
  }
  page.resetCredentials()
  Object.assign(page.credentials, { current_password: 'synthetic-old', username: 'A'.repeat(64) })
  await page.changeCredentials()
  assert.equal(calls, 1)
  assert.equal(events, 0)
  assert.equal(page.errors.account, 'current password is incorrect')
  assert.equal(page.saving.value, false)
  props.section = 'gateway'
  await vue.nextTick()
  assert.equal(page.credentials.current_password, '')
  assert.equal(page.errors.account, '')
})

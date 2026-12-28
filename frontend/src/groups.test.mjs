import assert from 'node:assert/strict'
import test from 'node:test'
import { setup } from './test/setup.mjs'

const one = { id: 1, route_alias: 'one', available: true, cost_type: 'free' }
const two = { id: 2, route_alias: 'two', available: true, cost_type: 'free' }
const group = { id: 3, revision: 'first', name: 'group', enabled: true, routes: [one, two] }

for (const action of ['save', 'move']) {
  test('a late group ' + action + ' keeps member details read since the write, even when refresh fails', async () => {
    const pending = Promise.withResolvers()
    const sent = Promise.withResolvers()
    let listed = group
    const page = await setup('./pages/GroupsPage.vue', async (path, init) => {
      if (init?.method === 'PATCH') {
        sent.resolve(JSON.parse(init.body))
        return pending.promise
      }
      if (path === '/routes') return { items: [one, two] }
      if (!listed) throw new Error('refresh failed')
      return { items: [listed] }
    })
    await page.load()
    const original = page.groups.value[0]
    if (action === 'save') {
      page.openEdit(original)
      page.form.enabled = false
    }
    const writing = action === 'save' ? page.save() : page.move(original, 0, 1)
    const body = await sent.promise
    const stored = {
      ...group, enabled: body.enabled, revision: 'saved',
      routes: body.route_ids.map(id => id === 1 ? one : two),
    }
    // A Route edit is independent of this group's membership and its revision.
    listed = { ...stored, routes: stored.routes.map(r => r.id === 1 ? { ...r, route_alias: 'renamed', cost_type: 'paid', available: false } : r) }
    await page.load()
    assert.ok(page.groups.value[0].routes.some(r => r.route_alias === 'renamed'))
    listed = null
    pending.resolve(stored)
    await writing
    await new Promise(resolve => setImmediate(resolve))
    assert.match(page.loadError.value, /refresh failed/)
    const actual = page.groups.value[0]
    assert.deepEqual(Array.from(actual.routes, r => r.id), body.route_ids)
    assert.equal(actual.enabled, body.enabled)
    assert.equal(actual.revision, 'saved')
    const member = actual.routes.find(r => r.id === 1)
    assert.deepEqual([member.route_alias, member.cost_type, member.available], ['renamed', 'paid', false])
  })
}

test('a group refresh before submission does not hide fresher details from the response', async () => {
  let fail = false
  const page = await setup('./pages/GroupsPage.vue', async (path, init) => {
    if (init?.method === 'PATCH') {
      fail = true
      return { ...group, routes: [{ ...one, route_alias: 'renamed' }, two] }
    }
    if (path === '/routes') return { items: [one, two] }
    if (fail) throw new Error('refresh failed')
    return { items: [structuredClone(group)] }
  })
  await page.load()
  page.openEdit(page.groups.value[0])
  await page.load()
  await page.save()
  assert.match(page.loadError.value, /refresh failed/)
  assert.equal(page.groups.value[0].routes[0].route_alias, 'renamed')
})

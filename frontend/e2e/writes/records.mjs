import assert from 'node:assert/strict'
import { test } from 'node:test'
import { group, route } from '../admin.fixture.mjs'
import { until } from '../harness.mjs'
import { failure, gate, pages, recordPage } from './fixture.mjs'

for (const kind of Object.keys(pages)) {
  test(`${kind}: a saved record can be edited again before the list is refreshed, or when that fails`, async () => {
    for (const fails of [false, true]) {
      await recordPage(kind, async ({ server, store, row, edit, nameField, flagField, submit, closed, ids: [id, other], name, flag, pageError, settled }) => {
        const [first, second] = [gate(), gate()]
        Object.assign(server, { reads: first, readFails: fails })
        await edit('one').click()
        await flagField.uncheck()
        await submit(id)
        await closed()
        if (fails) {
          first.open()
          await until(async () => assert.equal(await pageError.textContent(), '已保存，但列表刷新失败：synthetic failure'))
        }
        await edit('one').click()
        assert.equal(await flagField.isChecked(), false)
        await nameField.fill('renamed')
        Object.assign(server, { reads: second, readFails: false })
        store(other, { [name]: 'moved' }) // tells the second list from what the page knows itself
        const body = await submit(id)
        assert.deepEqual([body.revision, body[name], body[flag]], [`${id}-2`, 'renamed', false])
        await closed()
        second.open()
        await row('moved').waitFor()
        // The first list is older than the second save.
        first.open()
        await settled()
        assert.deepEqual([await row('renamed').count(), await row('moved').count()], [1, 1])
        server.reads = null
        await edit('renamed').click()
        assert.equal((await submit(id)).revision, `${id}-3`)
      })
    }
  })

  test(`${kind}: the answer to an abandoned save leaves the dialog opened since alone`, async () => {
    for (const fails of [false, true]) {
      for (const [first, next] of pages[kind].create ? [['edit', 'edit'], ['edit', 'create'], ['create', 'edit']] : [['edit', 'edit']]) {
        await recordPage(kind, async ({ page, dialog, server, row, edit, nameField, submit, add, submitNew, cancel, closed, ids: [id, other], pageError }) => {
          Object.assign(server, { writes: gate(), writeFails: fails })
          if (first === 'edit') {
            await edit('one').click()
            await nameField.fill('renamed')
            await submit(id)
          } else {
            await add('renamed')
            await submitNew()
          }
          // What was sent can no longer be changed, only left.
          assert.equal(await dialog.locator('.modal-body').evaluate(body => body.inert), true)
          await cancel()
          await closed()
          if (first === 'edit') assert.equal(await edit('one').isDisabled(), true) // it still shows the old values
          if (next === 'edit') await edit('two').click()
          else await add('draft')
          await nameField.fill('draft')
          server.writes.open()
          if (fails) await until(async () => assert.match(await pageError.textContent(), /^「(one|renamed)」没有保存：synthetic failure$/))
          else await row('renamed').waitFor()
          if (kind === 'Key' && first === 'create' && !fails) await page.getByRole('button', { name: '我已安全保存' }).click()
          assert.equal(await nameField.inputValue(), 'draft')
          assert.equal(await dialog.locator('.form-error').count(), 0)
          if (fails && next === 'edit') {
            // The message was behind the dialog, so saving another record must not remove it.
            server.writeFails = false
            await submit(other)
            await row('draft').waitFor()
            await closed()
            assert.match(await pageError.textContent(), /没有保存/)
            await page.getByRole('button', { name: '知道了' }).click()
            assert.equal(await pageError.count(), 0)
          } else await cancel()
          if (first === 'create' && fails) return
          const shown = fails ? 'one' : 'renamed'
          await edit(shown).click()
          assert.equal(await nameField.inputValue(), shown)
        })
      }
    }
  })

  test(`${kind}: a record changed elsewhere is not overwritten, and only its new state can be edited next`, async () => {
    for (const fails of [false, true]) {
      await recordPage(kind, async ({ page, dialog, server, store, edit, nameField, submit, cancel, closed, ids: [id], name, flag, flagField, pageError }) => {
        await edit('one').click()
        await nameField.fill('draft')
        store(id, { [flag]: false })
        for (let attempt = 0; attempt < 2; attempt += 1) {
          if (attempt) Object.assign(server, { reads: gate(), readFails: fails, others: gate(), othersFail: true })
          assert.equal((await submit(id)).revision, `${id}-1`) // never moved on to the newer one by itself
          await until(async () => assert.match(await dialog.locator('.form-error').textContent(), /已被其他操作修改。草稿仍保留/))
          assert.equal(await nameField.inputValue(), 'draft')
        }
        // Forget what the first refresh brought: the row is locked until it is read again.
        await cancel()
        await closed()
        assert.equal(await edit('one').isDisabled(), true)
        const { reads, others } = server
        reads.open()
        if (fails) {
          // The rest of the page still loads, which must not hold back the way out.
          await until(async () => assert.equal(await pageError.textContent(), 'synthetic failure'))
          assert.equal(await edit('one').isDisabled(), true)
          Object.assign(server, { reads: null, readFails: false, others: null, othersFail: false })
          await page.getByRole('button', { name: '重新读取' }).click()
        }
        // Without waiting for the rest of the page, or its failure.
        await edit('one').click()
        assert.equal(await flagField.isChecked(), false)
        others.open()
        await nameField.fill('draft')
        const body = await submit(id)
        assert.deepEqual([body.revision, body[name], body[flag]], [`${id}-2`, 'draft', false])
        await closed()
      })
    }
  })

  test(`${kind}: a dialog keeps the keyboard, and a form never holds another record's values`, () => recordPage(kind, async ({ page, dialog, edit, nameField, flagField, submit, ids: [, other], name, flag }) => {
    await edit('one').focus()
    await page.keyboard.press('Enter')
    await flagField.uncheck()
    for (const back of ['Tab', 'Shift+Tab']) {
      await nameField.focus()
      for (let step = 0; step < 60; step += 1) {
        await page.keyboard.press(back)
        assert.equal(await dialog.evaluate(panel => panel.contains(document.activeElement)), true)
      }
    }
    // No keyboard or pointer gets there any more, a script does.
    await edit('two').dispatchEvent('click')
    await until(async () => assert.equal(await nameField.inputValue(), 'two'))
    const body = await submit(other)
    assert.deepEqual([body.revision, body[name], body[flag]], [`${other}-1`, 'two', true])
  }))

  if (pages[kind].create) test(`${kind}: a created record is listed and can be edited even if the list cannot be read`, () => recordPage(kind, async ({ page, server, edit, add, submitNew, submit, nameField, name, pageError }) => {
    await add('created')
    server.readFails = true
    await submitNew()
    if (kind === 'Key') await page.getByRole('button', { name: '我已安全保存' }).click()
    await until(async () => assert.equal(await pageError.textContent(), '已保存，但列表刷新失败：synthetic failure'))
    await edit('created').click()
    await nameField.fill('renamed')
    const body = await submit(99)
    assert.deepEqual([body.revision, body[name]], ['99-1', 'renamed'])
  }))

  test(`${kind}: a late answer to a save never brings an older record back`, () => recordPage(kind, async ({ page, server, store, row, edit, flagField, submit, cancel, visit, ids: [id], name, flag, pageError }) => {
    server.answers = gate()
    await edit('one').click()
    await flagField.uncheck()
    await submit(id)
    await cancel()
    await visit('#/probe')
    store(id, { [name]: 'newest', [flag]: true })
    await visit()
    await row('newest').waitFor()
    server.readFails = true
    server.answers.open()
    await until(async () => assert.equal(await pageError.textContent(), '已保存，但列表刷新失败：synthetic failure'))
    // Which of both is newer cannot be known, so nothing starts from either.
    assert.equal(await edit('newest').isDisabled(), true)
    Object.assign(server, { readFails: false, answers: null })
    await page.getByRole('button', { name: '重新读取' }).click()
    await edit('newest').click()
    assert.equal(await flagField.isChecked(), true)
    assert.equal((await submit(id)).revision, `${id}-3`)
  }))

  if (pages[kind].create) test(`${kind}: a late answer to its creation does not undo what happened to a record since`, async () => {
    for (const since of ['edited', 'deleted', 'left', ...(pages[kind].rereads ? ['changed elsewhere'] : [])]) {
      await recordPage(kind, async ({ page, dialog, server, store, row, edit, erase, add, submitNew, submit, cancel, closed, visit, nameField, flagField, flag, ids: [, other], pageError }) => {
        const { answers } = Object.assign(server, { answers: gate() })
        await add('created')
        await submitNew()
        server.answers = null
        await cancel()
        await edit('two').click()
        await nameField.fill('moved')
        await submit(other)
        await row('created').waitFor() // listed before its creation was answered
        if (since === 'deleted') {
          await erase(99, 'created')
          await until(async () => assert.equal(await row('created').count(), 0))
        } else if (since === 'changed elsewhere') store(99, { [flag]: false })
        else {
          await edit('created').click()
          await flagField.uncheck()
          await submit(99)
          await closed()
        }
        await until(async () => assert.equal(await edit('moved').isDisabled(), false))
        server.readFails = true
        if (since === 'left') {
          await visit('#/probe')
          await visit()
          await until(async () => assert.equal(await pageError.textContent(), 'synthetic failure'))
        }
        answers.open()
        if (kind === 'Key' && since !== 'deleted') await page.getByRole('button', { name: '我已安全保存' }).click()
        await until(async () => assert.equal(await pageError.textContent(), '已保存，但列表刷新失败：synthetic failure'))
        assert.equal(await dialog.count(), 0) // no key that works no more
        if (since === 'deleted' || since === 'left') assert.equal(await row('created').count(), 0)
        else assert.equal(await edit('created').isDisabled(), !(kind === 'Provider' && since === 'edited'))
        server.readFails = false
        await page.getByRole('button', { name: '重新读取' }).click()
        if (since === 'deleted') {
          await row('moved').waitFor()
          assert.equal(await row('created').count(), 0)
          return
        }
        await edit('created').click()
        assert.equal(await flagField.isChecked(), false)
        const body = await submit(99)
        assert.deepEqual([body.revision, body[flag]], ['99-2', false])
      })
    }
  })
}

test('a delayed reorder cannot bring back an old route alias after revisiting Groups', () =>
  recordPage('Group', async ({ server, sent, visit, row, settled, pageError }) => {
    const pending = server.answers = gate()
    const names = () => row('one').locator('.route-order strong').allTextContents()
    try {
      await sent('PATCH /model-groups/51', () => row('one').getByRole('button', { name: '下移' }).first().click())
      await until(() => assert.equal(server.rows[0].revision, '51-2'))
      await visit('#/probe')
      await row('one').waitFor({ state: 'detached' })
      // Rename the member elsewhere, keeping the group revision and order.
      server.rows = server.rows.map(group => group.id !== 51 ? group : {
        ...group, routes: group.routes.map(item => item.id === 21 ? { ...item, route_alias: 'renamed' } : item),
      })
      await visit()
      await until(async () => assert.deepEqual(await names(), ['route-beta', 'renamed']))
      server.readFails = true
      pending.open()
      await settled()
      assert.match(await pageError.textContent(), /列表刷新失败/)
      assert.deepEqual(await names(), ['route-beta', 'renamed'])
    } finally { pending.open() }
  }))

test('a group is reordered from its saved state, one step at a time', () => recordPage('Group', async ({ page, server, store, row, edit, flagField, submit, closed, sent, ids: [id], pageError }) => {
  const down = row('one').getByRole('button', { name: '下移' }).first()
  const move = async () => (await sent(`PATCH /model-groups/${id}`, () => down.click())).body
  const slow = gate()
  server.reads = slow
  await edit('one').click()
  await flagField.uncheck()
  await submit(id)
  await closed()
  server.writes = gate()
  assert.deepEqual(await move(), { revision: `${id}-2`, name: 'one', enabled: false, public_visible: true, route_ids: [22, 21] })
  assert.equal(await down.isDisabled(), true)
  server.writes.open()
  await until(async () => assert.deepEqual(await row('one').locator('.route-order strong').allTextContents(), ['route-beta', 'route-alpha']))
  Object.assign(server, { reads: null, writes: null })
  slow.open()
  store(id, { name: 'moved' })
  await move()
  await until(async () => assert.equal(await pageError.textContent(), '「one」没有调整顺序：这条配置已被其他操作修改。请在最新内容上重新修改。'))
  await page.getByRole('heading', { name: 'moved' }).waitFor()
}))

for (const kind of ['Provider', 'Group', 'Key']) {
  test(`${kind}: a record is listed when created, whatever else was saved meanwhile`, () => recordPage(kind, async ({ page, server, row, edit, add, submitNew, submit, cancel, nameField, ids: [id], pageError }) => {
    const [saving, creating] = [gate(), gate()]
    server.answers = saving
    await edit('one').click()
    await nameField.fill('renamed')
    await submit(id)
    await cancel()
    server.answers = creating
    await add('created')
    await submitNew()
    await cancel()
    server.readFails = true
    saving.open()
    await row('renamed').waitFor()
    await until(async () => assert.equal(await pageError.textContent(), '已保存，但列表刷新失败：synthetic failure'))
    creating.open()
    await row('created').waitFor()
    if (kind === 'Key') await page.getByRole('button', { name: '我已安全保存' }).click()
    assert.equal(await edit('created').isDisabled(), false)
  }))
}

for (const kind of ['Route', 'Provider', 'Group']) {
  test(`${kind}: a record that was changed back is not taken for the one a save began with`, () => recordPage(kind, async ({ page, server, row, edit, flagField, submit, cancel, visit, ids: [id], pageError, settled }) => {
    const before = server.rows
    const { answers } = Object.assign(server, { answers: gate() })
    await edit('one').click()
    await flagField.uncheck()
    await submit(id)
    await cancel()
    await visit('#/probe')
    server.rows = before // same content, same revision
    await visit()
    await row('one').waitFor()
    server.readFails = true
    answers.open()
    await until(async () => assert.equal(await pageError.textContent(), '已保存，但列表刷新失败：synthetic failure'))
    assert.equal(await edit('one').isDisabled(), true)
    server.readFails = false
    await page.getByRole('button', { name: '重新读取' }).click()
    await edit('one').click()
    assert.equal(await flagField.isChecked(), true)
    await settled()
  }))
}

for (const kind of ['Route', 'Provider', 'Group', 'Key']) {
  test(`${kind}: a list read before a save does not bring the old record back when the next one fails`, async () => {
    for (const lateFirst of [false, true]) {
      await recordPage(kind, async ({ page, server, row, edit, nameField, submit, cancel, visit, sent, pageError, settled, ids: [id] }) => {
        const [writes, early, late] = [gate(), gate(), gate()]
        const path = `GET ${pages[kind].path}`
        server.writes = writes
        await edit('one').click()
        await nameField.fill('renamed')
        await submit(id)
        await cancel()
        await visit('#/probe')
        server.reads = early
        await sent(path, () => visit())
        Object.assign(server, { reads: late, readFails: true })
        await sent(path, () => writes.open())
        for (const answer of lateFirst ? [late, early] : [early, late]) {
          answer.open()
          await page.waitForTimeout(60)
        }
        await row('renamed').waitFor()
        await settled()
        assert.equal(await row('one').count(), 0)
        assert.equal(await edit('renamed').isDisabled(), true)
        assert.equal(await pageError.textContent(), '已保存，但列表刷新失败：synthetic failure')
        Object.assign(server, { reads: null, readFails: false, writes: null })
        await page.getByRole('button', { name: '重新读取' }).click()
        await until(async () => assert.equal(await edit('renamed').isDisabled(), false))
        await edit('renamed').click()
        await nameField.fill('again')
        assert.equal((await submit(id)).revision, `${id}-2`)
        await row('again').waitFor()
      })
    }
  })
}

test('an old list is not shown because something else could not be read', async () => {
  for (const kind of ['Provider', 'Group', 'Key']) {
    await recordPage(kind, async ({ page, server, row, edit, nameField, submit, cancel, visit, sent, pageError, ids: [id] }) => {
      const [writes, early, late] = [gate(), gate(), gate()]
      const path = `GET ${pages[kind].path}`
      server.writes = writes
      await edit('one').click()
      await nameField.fill('renamed')
      await submit(id)
      await cancel()
      await visit('#/probe')
      server.reads = early
      await sent(path, () => visit())
      Object.assign(server, { reads: late, othersFail: true })
      await sent(path, () => writes.open())
      await pageError.waitFor()
      early.open()
      await page.waitForTimeout(100)
      assert.equal(await row('one').count(), 0)
      late.open()
      await row('renamed').waitFor()
      assert.equal(await edit('renamed').isDisabled(), false)
    })
  }
})

test('a write that ends on another page locks what it may have changed there until that is read', async () => {
  const erasing = gate()
  let members = [route({ id: 77, route_alias: 'doomed' }), route({ id: 78, route_alias: 'kept' })], broken = false
  await recordPage('Provider', async ({ page, row, sent, visit, settled }) => {
    await visit('#/routes')
    page.once('dialog', prompt => prompt.accept())
    await sent('DELETE /routes/77', () => page.locator('main tbody tr').filter({ hasText: 'doomed' }).getByRole('button', { name: '删除' }).click())
    await visit('#/groups')
    const buttons = ['编辑', '删除', '按费用排序并保存'].map(name => row('chat').getByRole('button', { name }))
    await buttons[0].waitFor()
    assert.equal(await buttons[0].isDisabled(), false)
    broken = true
    await sent('GET /model-groups', () => erasing.open())
    await page.getByRole('button', { name: '重新读取' }).waitFor()
    await settled()
    for (const button of buttons) assert.equal(await button.isDisabled(), true)
    broken = false
    await page.getByRole('button', { name: '重新读取' }).click()
    await row('chat').getByText('doomed').waitFor({ state: 'detached' })
    for (const button of buttons) assert.equal(await button.isDisabled(), false)
  }, {
    'GET /routes': () => ({ body: { items: members } }), 'GET /route-health': () => ({ body: { items: [], alerts: [] } }), 'GET /routes/77/references': () => ({ body: { affected_groups: [] } }),
    'DELETE /routes/77': async () => { await erasing.passed; members = members.slice(1); return { status: 204 } },
    'GET /model-groups': () => broken ? failure : { body: { items: [group({ id: 51, name: 'chat', routes: members })] } },
  })
})

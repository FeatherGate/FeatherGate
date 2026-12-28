import assert from 'node:assert/strict'
import { test } from 'node:test'
import { list } from '../admin.fixture.mjs'
import { gate, pages, recordPage } from './fixture.mjs'

async function confirm(page, button, accept = true) {
  const asked = page.waitForEvent('dialog').then(async prompt => {
    const text = prompt.message()
    if (accept) await prompt.accept()
    else await prompt.dismiss()
    return text
  })
  await button.click()
  return asked
}

for (const [kind, action] of [['Provider', '删除'], ['Group', '删除'], ['Key', '删除'], ['Key', '轮换']]) {
  const { path, ids: [id], make } = pages[kind]
  const rotate = action === '轮换'
  const match = rotate ? `POST /keys/${id}/rotate` : `DELETE ${path}/${id}`
  const label = kind === 'Group' ? 'Model Group' : kind

  test(`${match} never sends an unguarded request`, async () => {
    for (const revision of [undefined, '  ', 42]) {
      await recordPage(kind, async ({ page, row, pageError, requests, settled }) => {
        await confirm(page, row('one').getByRole('button', { name: action }))
        await settled()
        assert.equal(await pageError.textContent(), `「one」没有${action}：缺少 ${label} 版本，请重新读取后再确认${action}。`)
        assert.equal(requests.some(req => req.method !== 'GET'), false)
        assert.equal(await page.getByRole('dialog').count(), 0)
      }, { [`GET ${path}`]: list(make({ name: 'one', revision })) })
    }
  })

  test(`${match} requires a fresh confirmation after a conflict and stays locked if the read fails`, () =>
    recordPage(kind, async ({ page, server, store, row, edit, sent, requests, settled, dialog, pageError }) => {
      const button = text => row(text).getByRole('button', { name: action })
      const writes = () => requests.filter(req => req.method !== 'GET').length
      const submit = async (text, revision) => {
        const request = await sent(match, async () => {
          const question = await confirm(page, button(text))
          assert.ok(question.includes(`「${text}」`))
          if (kind === 'Provider') assert.match(question, /所有模型和 Route.*Model Group 本身会保留/)
        })
        assert.equal(request.headers['x-config-revision'], revision)
        assert.deepEqual(request.query, kind === 'Provider' ? { confirm: 'true' } : {})
        assert.deepEqual(request.body, rotate ? {} : undefined)
        await settled()
      }

      store(id, { name: 'renamed' })
      await submit('one', `${id}-1`)
      assert.equal(writes(), 1)
      assert.match(await pageError.textContent(), new RegExp(`^「one」没有${action}：这条配置已被其他操作修改`))
      assert.equal(await dialog.count(), 0)
      assert.equal(await button('renamed').isEnabled(), true)
      await page.getByRole('button', { name: '知道了' }).click()
      assert.match(await confirm(page, button('renamed'), false), /「renamed」/)
      await settled()
      assert.equal(writes(), 1)

      server.readFails = true
      store(id, { name: 'latest' })
      await submit('renamed', `${id}-2`)
      assert.equal(writes(), 2)
      assert.equal(await dialog.count(), 0)
      const [reason, failed] = await pageError.allTextContents()
      assert.match(reason, new RegExp(`^「renamed」没有${action}：这条配置已被其他操作修改`))
      assert.equal(failed, 'synthetic failure')
      assert.equal(await button('renamed').isDisabled(), true)
      assert.equal(await edit('renamed').isDisabled(), true)
      assert.equal(await button('two').isEnabled(), true)

      server.readFails = false
      await page.getByRole('button', { name: '重新读取' }).click()
      await row('latest').waitFor()
      await settled()
      assert.equal(writes(), 2)
      await submit('latest', `${id}-3`)
      assert.equal(writes(), 3)
      if (rotate) {
        assert.equal(await dialog.locator('.secret-once code').textContent(), 'sk-gw-abcdef-rotated-abcd')
        assert.match(await row('latest').textContent(), /…abcd/)
      } else {
        assert.equal(await row('latest').count(), 0)
        assert.equal(server.rows.some(item => item.id === id), false)
      }
    }))
}

test('a rotation preserves the usage time when the next list fails', () =>
  recordPage('Key', async ({ page, server, row, sent, settled, pageError }) => {
    const lastUsed = row('one').locator('td').nth(5)
    const original = await lastUsed.textContent()
    assert.notEqual(original, '—')
    server.readFails = true
    await sent('POST /keys/11/rotate', () => confirm(page, row('one').getByRole('button', { name: '轮换' })))
    await settled()
    assert.match(await pageError.textContent(), /已轮换，但列表刷新失败/)
    assert.match(await row('one').textContent(), /…abcd/)
    assert.equal(await lastUsed.textContent(), original)
  }))

for (const action of ['轮换', '删除']) {
  test(`a refused Key ${action} preserves its still valid secret arriving during the write`, () =>
    recordPage('Key', async ({ page, server, store, row, edit, add, submitNew, cancel, nameField, submit, sent, settled, dialog, pageError }) => {
      // A refresh can show a new key while the response carrying its secret is still in flight.
      const created = server.answers = gate()
      const pending = gate()
      try {
        await add('created')
        await submitNew()
        server.answers = null
        await cancel()
        await edit('two').click()
        await nameField.fill('moved')
        await submit(12)
        await row('created').waitFor()
        server.writes = pending
        const match = action === '轮换' ? 'POST /keys/99/rotate' : 'DELETE /keys/99'
        await sent(match, () => confirm(page, row('created').getByRole('button', { name: action })))
        created.open()
        const code = dialog.locator('.secret-once code')
        await code.waitFor()
        store(99, { name: 'renamed' })
        pending.open()
        await settled()
        assert.match(await pageError.textContent(), new RegExp(`^「created」没有${action}：`))
        assert.equal(await code.textContent(), 'sk-gw-abcdef-synthetic-wxyz')
        assert.equal(await row('renamed').count(), 1)
      } finally {
        created.open()
        pending.open()
      }
    }))
}

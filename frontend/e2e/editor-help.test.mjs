import assert from 'node:assert/strict'
import { test } from 'node:test'
import { NOW, group, key, list, provider, route } from './admin.fixture.mjs'
import { withWriteConsole } from './writes/fixture.mjs'

const routes = {
  'GET /providers': list(provider()),
  'GET /routes': list(route()),
  'GET /model-groups': list(group({ routes: [route()] })),
  'GET /route-health': () => ({ body: { items: [], alerts: [] } }),
  'GET /keys': list(key()),
  'GET /keys/reasoning-models': list(),
}
const button = (root, name) => root.getByRole('button', { name, exact: true })

for (const [pageName, create] of [
  ['providers', '添加 Provider'], ['keys', '生成 API Key'], ['groups', '创建 Model Group'], ['routes', null],
]) {
  test(pageName + ' editors keep their labels and the first Escape only dismisses help', () =>
    withWriteConsole({ hash: '#/' + pageName, now: NOW, routes }, async ({ page }) => {
      const dialog = page.getByRole('dialog')
      await button(page, '编辑').waitFor()
      for (const action of [create, '编辑'].filter(Boolean)) {
        await button(page, action).click()
        const fields = dialog.locator('.form-field:has(.setting-help)')
        await fields.first().waitFor()
        const issues = await fields.evaluateAll(nodes => nodes.flatMap(node => {
          const label = node.querySelector('label')
          const trigger = node.querySelector('.setting-help')
          const id = trigger.getAttribute('aria-describedby')
          const hint = document.getElementById(id)
          return label.control && node.contains(label.control) && !label.contains(trigger) &&
            trigger.type === 'button' && hint?.textContent.trim() &&
            label.control.getAttribute('aria-describedby')?.split(' ').includes(id) ? [] : [label.textContent]
        }))
        assert.deepEqual(issues, [])
        const help = fields.first().getByRole('button')
        await help.focus()
        await help.press('Enter')
        await page.getByRole('tooltip').waitFor()
        await page.keyboard.press('Escape')
        await page.getByRole('tooltip').waitFor({ state: 'hidden' })
        assert.equal(await dialog.count(), 1)
        await page.keyboard.press('Escape')
        await dialog.waitFor({ state: 'hidden' })
      }
    }))
}

test('on a phone reading a switch hint neither flips the switch nor discards the draft', () =>
  withWriteConsole({ hash: '#/groups', now: NOW, routes, viewport: { width: 360, height: 740 } }, async ({ page }) => {
    await button(page, '创建 Model Group').tap()
    const dialog = page.getByRole('dialog')
    const name = dialog.getByLabel('公开 model ID', { exact: true })
    await name.fill('new-model')
    const toggle = dialog.getByRole('checkbox', { name: /^启用此组/ })
    const value = await toggle.isChecked()
    await dialog.locator('.form-field--toggle button').tap()
    const tip = page.getByRole('tooltip')
    await tip.waitFor()
    const box = await tip.boundingBox()
    assert.ok(box.x >= 0 && box.y >= 0 && box.x + box.width <= 360 && box.y + box.height <= 740)
    await page.keyboard.press('Escape')
    await page.keyboard.press('Escape')
    assert.equal(await name.inputValue(), 'new-model')
    assert.equal(await toggle.isChecked(), value)
    await button(dialog, '取消').tap()
    await dialog.waitFor({ state: 'detached' })
    assert.equal(await tip.count(), 0)
  }))

test('a long model group name leaves the form and its actions reachable on a phone', () =>
  withWriteConsole({
    hash: '#/groups', now: NOW, routes: { ...routes, 'GET /model-groups': list(group({ name: 'W'.repeat(500) })) },
    viewport: { width: 320, height: 568 },
  }, async ({ page }) => {
    await button(page, '编辑').tap()
    const dialog = page.getByRole('dialog')
    const box = await dialog.locator('.modal-body').boundingBox()
    assert.ok(box.height >= 128)
    const footer = await dialog.locator('.modal-footer').boundingBox()
    assert.ok(footer.y + footer.height <= 568 && footer.x + footer.width <= 320)
    await button(dialog, '取消').tap()
  }))

test('provider edits explain filtering and require a new key for a changed server', () =>
  withWriteConsole({ hash: '#/providers', now: NOW, routes }, async ({ page }) => {
    await button(page, '编辑').click()
    const dialog = page.getByRole('dialog')
    await dialog.getByLabel(/^同步模型来源/).fill('team')
    await dialog.getByText(/连续 3 次.*完整同步/).waitFor()
    await dialog.getByLabel('Base URL', { exact: true }).fill('https://another.invalid/v1')
    assert.ok(await dialog.locator('input[type=password]').evaluate(el => el.required))
    await dialog.getByText(/原密钥不会沿用/).waitFor()
  }))

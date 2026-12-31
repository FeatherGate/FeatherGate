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

async function checkHelp(page, dialog, name, rule) {
  const help = button(dialog, '了解' + name)
  await help.scrollIntoViewIfNeeded()
  await help.focus()
  await help.press('Enter')
  const tip = page.getByRole('tooltip')
  await tip.waitFor()
  assert.equal(await help.getAttribute('aria-describedby'), await tip.getAttribute('id'))
  assert.match(await tip.innerText(), rule)
  await page.keyboard.press('Escape')
  await tip.waitFor({ state: 'hidden' })
  assert.equal(await dialog.count(), 1)
}

const fieldHints = {
  providers: [/API Key/, /^同步模型来源/],
  keys: [/^保存提示词与模型输出$/],
  groups: [],
  routes: [/^公开直连$/],
}

for (const [pageName, create] of [
  ['providers', '添加 Provider'], ['keys', '生成 API Key'], ['groups', '创建 Model Group'], ['routes', null],
]) {
  test(pageName + ' editors keep their labels and the first Escape only dismisses help', () =>
    withWriteConsole({ hash: '#/' + pageName, now: NOW, routes }, async ({ page }) => {
      const dialog = page.getByRole('dialog')
      await button(page, '编辑').waitFor()
      assert.equal(await page.locator('main .page-header p').count(), 0)
      if (pageName === 'routes') assert.equal(await page.locator('th:has-text("价格") .setting-help').count(), 0)
      if (pageName === 'groups') assert.equal(await page.locator('.order-action .setting-help').count(), 0)
      if (pageName === 'keys' || pageName === 'providers') {
        await page.locator('.topbar .display-trigger').click()
        await dialog.locator('[data-preference=zone]').selectOption('Asia/Tokyo')
        await button(dialog, '完成').click()
        await dialog.waitFor({ state: 'detached' })
      }
      for (const action of [create, '编辑'].filter(Boolean)) {
        await button(page, action).click()
        const fields = dialog.locator('.form-field')
        await fields.first().waitFor()
        const issues = await fields.evaluateAll(nodes => nodes.flatMap(node => {
          const label = node.querySelector('label')
          const trigger = node.querySelector('.setting-help')
          if (!label?.control || !node.contains(label.control)) return [node.textContent]
          if (!trigger) return []
          const id = trigger.getAttribute('aria-describedby')
          const hint = document.getElementById(id)
          return !label.contains(trigger) && trigger.type === 'button' && hint?.textContent.trim() &&
            label.control.getAttribute('aria-describedby')?.split(' ').includes(id) ? [] : [label.textContent]
        }))
        assert.deepEqual(issues, [])
        const hints = await dialog.locator('.form-field:has(.setting-help) label').allTextContents()
        assert.equal(hints.length, fieldHints[pageName].length, hints.join(', '))
        hints.forEach((label, i) => assert.match(label, fieldHints[pageName][i]))
        if (pageName === 'providers') {
          await dialog.getByRole('checkbox', { name: /下次 05:00（东京）/ }).waitFor()
          await checkHelp(page, dialog, '连接供应商', /Base URL.*版本路径/)
          await checkHelp(page, dialog, '同步模型来源（可选）', /owned_by.*完全匹配/)
        } else if (pageName === 'keys') {
          const id = await button(dialog, '了解调用限制').getAttribute('aria-describedby')
          for (const name of ['每分钟请求数（RPM）', '每日请求数']) {
            assert.equal(await dialog.getByLabel(name, { exact: true }).getAttribute('aria-describedby'), id)
          }
          await checkHelp(page, dialog, '模型权限', /以后新公开.*单独授权/s)
          await checkHelp(page, dialog, '调用限制', /过去 60 秒.*下次重置.*01:00（东京）.*429/)
          await checkHelp(page, dialog, '模型思考强度', /覆盖客户端.*最接近/)
        } else if (pageName === 'groups') {
          await checkHelp(page, dialog, '按优先顺序勾选线路', /可重试错误.*Responses/)
        } else {
          await checkHelp(page, dialog, '公开直连', /授权.*models/)
          await checkHelp(page, dialog, '费用', /输入和输出.*未知/)
          await checkHelp(page, dialog, '思考档位与映射', /xhigh.*max/)
          await checkHelp(page, dialog, '线路超时（秒）', /备用线路.*全局总时限/s)
        }
        await page.keyboard.press('Escape')
        await dialog.waitFor({ state: 'hidden' })
      }
    }))
}

test('route pricing, capability and limit help stays grouped and tracks manual overrides', () =>
  withWriteConsole({ hash: '#/routes', now: NOW, routes }, async ({ page }) => {
    await button(page, '编辑').click()
    const dialog = page.getByRole('dialog')
    await dialog.getByLabel('费用类型', { exact: true }).selectOption('paid')
    await checkHelp(page, dialog, '缓存与音频', /普通输入价.*每分钟价格/)
    await checkHelp(page, dialog, '长上下文计价', /超过阈值.*整次请求.*1 倍/)
    await checkHelp(page, dialog, '能力覆盖', /来源：上游目录/)
    await dialog.getByLabel('流式输出', { exact: true }).selectOption('unknown')
    await checkHelp(page, dialog, '能力覆盖', /手工设置：流式输出/)
    await dialog.getByLabel(/^最大输出/).fill('2048')
    await checkHelp(page, dialog, '模型容量', /手工设置：最大输出/)
    await dialog.getByRole('checkbox', { name: 'medium', exact: true }).check()
    assert.deepEqual(await dialog.locator('.form-field:has(.setting-help) label').allTextContents(), ['公开直连'])
    await button(dialog, '恢复上游默认').click()
    await checkHelp(page, dialog, '能力覆盖', /来源：跟随上游/)
  }))

test('provider schedules ignore stale summer times after the winter offset change', () =>
  withWriteConsole({ hash: '#/providers', now: NOW, routes: {
    ...routes,
    'GET /providers': list(
      provider({ next_sync_at: '2026-07-20T20:00:00Z' }),
      provider({ id: 32, auto_sync: false, next_sync_at: '2026-07-20T20:00:00Z' }),
      provider({ id: 33, next_sync_at: '2026-12-20T21:15:00Z' }),
    ),
  } }, async ({ page }) => {
    const dialog = page.getByRole('dialog')
    await page.locator('.topbar .display-trigger').click()
    await dialog.locator('[data-preference=zone]').selectOption('America/New_York')
    await button(dialog, '完成').click()
    await dialog.waitFor({ state: 'detached' })
    assert.match(await page.locator('#provider-31').innerText(), /下次 12\/20 15:00/)
    assert.doesNotMatch(await page.locator('#provider-32').innerText(), /下次/)
    assert.match(await page.locator('#provider-33').innerText(), /下次 12\/20 16:15/)
    await button(page.locator('#provider-33'), '编辑').click()
    await dialog.getByRole('checkbox', { name: /下次 16:15（纽约）/ }).waitFor()
    await button(dialog, '取消').click()
    await dialog.waitFor({ state: 'detached' })
    await button(page.locator('#provider-32'), '编辑').click()
    const toggle = dialog.getByRole('checkbox', { name: /下次 15:00（纽约）/ })
    assert.equal(await toggle.isChecked(), false)
    await toggle.check()
    assert.equal(await toggle.isChecked(), true)
  }))

test('on a phone reading a switch hint neither flips the switch nor discards the draft', () =>
  withWriteConsole({ hash: '#/keys', now: NOW, routes, viewport: { width: 360, height: 740 } }, async ({ page }) => {
    await button(page, '生成 API Key').tap()
    const dialog = page.getByRole('dialog')
    const name = dialog.getByLabel('名称', { exact: true })
    await name.fill('new-key')
    const toggle = dialog.getByRole('checkbox', { name: '保存提示词与模型输出', exact: true })
    const value = await toggle.isChecked()
    await button(dialog, '了解保存提示词与模型输出').tap()
    const tip = page.getByRole('tooltip')
    await tip.waitFor()
    assert.match(await tip.innerText(), /不会清除已保存的正文/)
    const box = await tip.boundingBox()
    assert.ok(box.x >= 0 && box.y >= 0 && box.x + box.width <= 360 && box.y + box.height <= 740)
    await page.keyboard.press('Escape')
    await page.keyboard.press('Escape')
    assert.equal(await name.inputValue(), 'new-key')
    assert.equal(await toggle.isChecked(), value)
    await toggle.check()
    await dialog.getByText(/管理员可在请求日志中查看正文/).waitFor()
    await dialog.getByLabel('正文保留时间', { exact: true }).selectOption('custom')
    await dialog.getByLabel('自定义天数', { exact: true }).waitFor()
    assert.deepEqual(await dialog.locator('.form-field:has(.setting-help) label').allTextContents(), ['保存提示词与模型输出'])
    await checkHelp(page, dialog, '保存提示词与模型输出', /仅对新请求生效.*保留已有正文/)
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

import assert from 'node:assert/strict'
import { test } from 'node:test'
import { NOW } from './admin.fixture.mjs'
import { SETTINGS, withWriteConsole } from './writes/fixture.mjs'

const connect = '连接超时'
const failover = '切换线路前等待'
const privateAccess = '允许访问内网服务'
const button = (scope, name) => scope.getByRole('button', { name, exact: true })

function gateway(check, options = {}) {
  return withWriteConsole({
    hash: '#/settings', now: NOW, routes: { 'GET /settings': () => ({ body: SETTINGS }) }, ...options,
  }, async ({ page, requests, settled }) => {
    const content = page.locator('.settings-content')
    const field = name => content.getByLabel(new RegExp('^' + name))
    const help = name => button(content, '了解' + name)
    const tip = page.getByRole('tooltip')
    async function shown(name) {
      await tip.waitFor()
      const id = await tip.getAttribute('id')
      assert.ok(id)
      for (const control of [help(name), field(name)]) {
        assert.ok((await control.getAttribute('aria-describedby'))?.split(/\s+/).includes(id), name)
      }
    }
    await field(connect).waitFor()
    await tip.waitFor({ state: 'hidden' })
    await check({ page, content, help, field, tip, shown })
    await settled()
    assert.deepEqual(requests.filter(r => r.method !== 'GET'), [])
  })
}

test('hover help stays readable while the pointer moves onto the explanation', () => gateway(async ({ page, help, tip, shown }) => {
  // Users can read down the column without first moving the pointer away.
  for (const name of ['上传超时', connect, failover]) {
    await help(name).hover()
    await shown(name)
  }
  const text = await tip.innerText()
  assert.match(text, /(?<!非)流式/)
  assert.match(text, /非流式/)
  assert.match(text, /120/)
  await tip.hover()
  await page.clock.runFor(1000)
  assert.equal(await tip.isVisible(), true)
  await page.mouse.move(0, 0)
  await page.clock.runFor(1000)
  await tip.waitFor({ state: 'hidden' })
}, { timers: 'manual' }))

test('keyboard help switches fields and Escape keeps focus and the unsaved draft', () => gateway(async ({ page, content, field, help, tip, shown }) => {
  await field(connect).fill('17')
  await help(connect).press('Tab')
  await page.keyboard.press('Shift+Tab')
  await shown(connect)
  await help(failover).focus()
  await shown(failover)
  await page.keyboard.press('Escape')
  await tip.waitFor({ state: 'hidden' })
  assert.ok(await help(failover).evaluate(el => el === document.activeElement))
  assert.equal(await field(connect).inputValue(), '17')

  await help(connect).click()
  await shown(connect)
  await button(page, '日志保留').click()
  await button(content, '保存保留策略').waitFor()
  await tip.waitFor({ state: 'hidden' })
  await button(page, '网关设置').click()
  assert.equal(await field(connect).inputValue(), '17')
}))

test('touch help fits a phone and closes on a second or outside tap without toggling the checkbox', () => gateway(async ({ page, content, field, help, tip, shown }) => {
  const checkbox = field(privateAccess)
  const trigger = help(privateAccess)
  await trigger.tap()
  await shown(privateAccess)
  assert.equal(await checkbox.isChecked(), false)
  await trigger.tap()
  await tip.waitFor({ state: 'hidden' })
  assert.equal(await checkbox.isChecked(), false)

  await help(failover).tap()
  await shown(failover)
  const { x, y, width, height } = await tip.boundingBox()
  const viewport = page.viewportSize()
  assert.ok(x >= 0 && y >= 0 && x + width <= viewport.width && y + height <= viewport.height)
  await content.getByRole('heading').first().tap()
  await tip.waitFor({ state: 'hidden' })
  assert.equal(await field(failover).inputValue(), String(SETTINGS.timeouts.failover_after))
}, { viewport: { width: 390, height: 844 } }))

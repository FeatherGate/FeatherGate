import assert from 'node:assert/strict'
import { after, before, test } from 'node:test'
import { attempt, list, NOW, requestRow } from './admin.fixture.mjs'
import { labelled, launch, sentBy, until, withConsole } from './harness.mjs'

let browser
before(async () => { browser = await launch() })
after(() => browser?.close())

const defaults = ['time', 'keyModel', 'route', 'result', 'timing', 'tokens', 'cost', 'reasoning', 'details']
const measured = requestRow({
  fallback_count: 1, attempts: [
    attempt({ route_alias: 'route-beta', status: 'failed', http_status: 429, duration_ms: 100 }),
    attempt({ ordinal: 2, duration_ms: 1400 }),
  ],
  first_event_ms: 105, ttft_ms: 320, first_visible_text_ms: 485,
  tps: 37.25, tps_basis: 'output_arrival', tps_quality: 'approximate',
  input_tokens: 1200, cached_input_tokens: 900, output_tokens: 44, reasoning_tokens: 19, cache_write_tokens: 256,
  cost_nano: 4_200_001,
})

function logs({ rows = [measured], total = rows.length, hash = '#/requests', viewport }, body) {
  return withConsole(browser, {
    hash, viewport, now: NOW, routes: {
      'GET /requests': () => ({ body: { items: rows, total } }),
      'GET /keys': list(), 'GET /model-groups': list(), 'GET /routes': list(), 'GET /providers': list(),
    },
  }, async context => {
    const { page, settled } = context
    const table = page.locator('.gw-pages-requests table')
    const toggle = page.locator('[data-column-toggle]')
    const panel = page.locator('[data-column-panel]')
    const option = id => panel.locator(`[data-column-id="${id}"]`)
    const cells = id => table.locator(`tbody td[data-column="${id}"]`)
    const columns = () => table.locator('thead th').evaluateAll(items => items.map(item => item.dataset.column))
    await table.locator('tbody td').first().waitFor()
    await settled()
    await body({ ...context, table, toggle, panel, option, cells, columns })
  })
}

test('keyboard changes apply immediately and persist without resubmitting filters or losing a draft', () => logs({
  hash: '#/requests?model=general-chat', total: 65,
}, async ({ page, requests, settled, toggle, panel, option, cells, columns }) => {
  assert.deepEqual(await columns(), defaults)
  await sentBy(requests, 'GET /requests', () => page.getByRole('button', { name: '下一页' }).click())
  await settled()
  const draft = labelled(page.locator('.gw-pages-filters'), '模型')
  await draft.fill('unsubmitted')
  const reads = () => requests.filter(request => request.path === '/requests')
  assert.deepEqual(reads().at(-1).query, { limit: '30', offset: '30', model: 'general-chat' })
  await toggle.scrollIntoViewIfNeeded()
  await toggle.press('Enter')
  await panel.waitFor()
  assert.equal(await toggle.getAttribute('aria-expanded'), 'true')
  await panel.locator('[data-column-id]:focus').waitFor()
  await option('firstText').press('Space')
  assert.equal(await cells('firstText').textContent(), '485 ms')
  assert.equal(await panel.isVisible(), true)
  await page.keyboard.press('Escape')
  await panel.waitFor({ state: 'hidden' })
  assert.equal(await toggle.evaluate(el => el === document.activeElement), true)
  assert.equal(await toggle.getAttribute('aria-expanded'), 'false')
  await settled()
  assert.equal(reads().length, 2)
  assert.equal(await draft.inputValue(), 'unsubmitted')
  assert.equal(new URL(page.url()).hash, '#/requests?model=general-chat')
  assert.match(await page.locator('.pagination > span').textContent(), /第 2 \/ 3 页/)

  await page.reload()
  await cells('firstText').waitFor()
  await toggle.click()
  assert.equal(await option('firstText').isChecked(), true)
  await panel.locator('[data-column-reset]').click()
  assert.deepEqual(await columns(), defaults)
  await settled()
  assert.equal(reads().length, 3)
  await page.reload()
  await cells('cost').waitFor()
  assert.deepEqual(await columns(), defaults)
}))

test('a blocked save warns immediately and keeps the column visible until reload', () =>
  logs({}, async ({ page, toggle, panel, option, cells, columns }) => {
    await page.evaluate(() => {
      Storage.prototype.setItem = () => { throw new DOMException('Storage blocked', 'SecurityError') }
    })
    await toggle.click()
    await option('tps').check()
    await panel.locator('[data-column-storage-warning]').waitFor()
    await page.keyboard.press('Escape')
    assert.match(await cells('tps').textContent(), /37\.25/)
    await page.reload()
    await cells('cost').waitFor()
    assert.deepEqual(await columns(), defaults)
  }))

test('measured values, free and unknown costs, and optional fields stay distinct when columns are combined', () => logs({
  rows: [
    measured, requestRow({ id: 'free', cost_nano: 0, delivery_mode: 'nonstream_synthesized', tps: 90, tps_quality: 'real' }),
    requestRow({ id: 'unknown' }), requestRow({ id: 'unfinished', state: 'interrupted', cost_nano: 0 }),
  ],
}, async ({ page, toggle, panel, option, cells, columns }) => {
  const text = id => cells(id).first().textContent()
  assert.deepEqual(await cells('cost').allTextContents(), ['$0.004200001', '$0', '未知', '—'])
  assert.match(await text('result'), /重试 1 次/)
  assert.match(await text('tokens'), /1,200 \/ 44.*75\.0%/)
  assert.match(await text('timing'), /1\.50 s.*320 ms/)
  await toggle.click()
  for (const id of ['endpoint', 'source', 'firstText', 'tps', 'reasoningTokens', 'cacheWrite', 'retries', 'delivery', 'streamOutcome']) {
    await option(id).check()
  }
  assert.match(await text('endpoint'), /chat\/completions|Chat Completions/)
  assert.match(await text('source'), /API/)
  assert.equal(await text('firstText'), '485 ms')
  assert.match(await text('tps'), /37\.25 tokens\/s.*近似/)
  assert.equal(await cells('tps').nth(1).textContent(), '—')
  assert.equal(await cells('firstText').nth(2).textContent(), '—')
  assert.equal(await text('reasoningTokens'), '19')
  assert.doesNotMatch(await text('tokens'), /思考 19/)
  assert.equal(await text('cacheWrite'), '256')
  assert.match(await text('delivery'), /原生流式/)
  assert.match(await text('streamOutcome'), /正常结束/)
  assert.doesNotMatch(await text('result'), /重试/)
  assert.match(await text('retries'), /1 次/)
  await option('tokens').uncheck()
  assert.match(await text('cache'), /75\.0%/)
  await option('cache').uncheck()
  assert.ok(!(await columns()).includes('cache'))
  await option('tokens').check()
  assert.doesNotMatch(await text('tokens'), /75\.0%/)
  await option('duration').uncheck()
  assert.match(await text('timing'), /320 ms/)
  assert.doesNotMatch(await text('timing'), /1\.50 s/)
  await option('ttft').uncheck()
  assert.ok(!(await columns()).includes('timing'))
  await option('duration').check()
  assert.equal(await text('timing'), '1.50 s')
  await page.locator('.pagination > span').click()
  await panel.waitFor({ state: 'hidden' })
  await cells('details').first().getByRole('button').click()
  assert.match(await page.getByRole('dialog').textContent(), /\$0\.004200001/)
}))

test('the last selected field stays visible and the empty row spans the current headers including details', () =>
  logs({ rows: [] }, async ({ toggle, panel, option, columns, table }) => {
    const span = () => table.locator('tbody td').evaluate(cell => cell.colSpan)
    assert.equal(await span(), defaults.length)
    await toggle.click()
    const checked = await panel.locator('[data-column-id]:checked').evaluateAll(items => items.map(item => item.dataset.columnId))
    for (const id of checked) if (id !== 'time') await option(id).uncheck()
    assert.equal(await option('time').isDisabled(), true)
    assert.deepEqual(await columns(), ['time', 'details'])
    assert.equal(await span(), 2)
    await option('tps').check()
    await option('time').uncheck()
    assert.deepEqual(await columns(), ['tps', 'details'])
    assert.equal(await option('tps').isDisabled(), true)
    await panel.locator('[data-column-reset]').click()
    assert.equal(await span(), defaults.length)
  }))

for (const viewport of [{ width: 320, height: 640 }, { width: 1440, height: 950 }]) {
  test('all columns fit the page and keep their labels when switching to English at ' + viewport.width, () =>
    logs({ viewport }, async ({ page, toggle, panel, table, cells }) => {
      await toggle.click()
      for (const box of await panel.locator('[data-column-id]').all()) await box.check()
      await page.keyboard.press('Escape')
      await page.locator('.topbar .display-trigger').click()
      const dialog = page.getByRole('dialog')
      await dialog.locator('[data-preference=language]').selectOption('en')
      await dialog.locator('.modal-footer button').click()
      await dialog.waitFor({ state: 'detached' })
      await toggle.click()
      await panel.waitFor()
      assert.doesNotMatch(await panel.innerText(), /\p{Script=Han}/u)
      assert.ok(await panel.evaluate(el => {
        const box = el.getBoundingClientRect()
        return box.left >= -1 && box.right <= innerWidth + 1 && box.top >= -1 && box.bottom <= innerHeight + 1 &&
          el.scrollWidth <= el.clientWidth + 1
      }))
      await page.keyboard.press('Escape')
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true)
      assert.match(await cells('firstText').textContent(), /485 ms/)
      assert.doesNotMatch(await table.textContent(), /\p{Script=Han}/u)
      await until(async () => assert.ok(await table.evaluate(el => {
        const headers = [...el.tHead.rows[0].cells]
        const cells = [...el.tBodies[0].rows[0].cells]
        const cards = el.closest('.gw-cards')
        return (innerWidth > 760 ? !cards : !!cards) && headers.length === cells.length &&
          headers.every((head, i) => head.dataset.column === cells[i].dataset.column &&
            (!cards || cells[i].dataset.label === head.textContent.trim()))
      })))
    }))
}

test('a short landscape viewport can reach the last option, restore and close the picker', () =>
  logs({ viewport: { width: 640, height: 284 } }, async ({ page, toggle, panel, option, columns }) => {
    await toggle.click()
    await option('streamOutcome').check()
    assert.ok((await columns()).includes('streamOutcome'))
    await panel.locator('[data-column-reset]').click()
    assert.deepEqual(await columns(), defaults)
    await panel.locator('[data-column-done]').click()
    await panel.waitFor({ state: 'hidden' })
    assert.ok(await toggle.evaluate(el => el === document.activeElement))
    await page.setViewportSize({ width: 1280, height: 750 })
    await toggle.click()
    assert.equal(await panel.locator('[data-column-done]').count(), 0)
    await page.keyboard.press('Escape')
  }))

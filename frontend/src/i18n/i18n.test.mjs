import assert from 'node:assert/strict'
import { readdir } from 'node:fs/promises'
import test, { afterEach } from 'node:test'
import { computed } from 'vue'
import { defineMessages, language } from './core.ts'
import { addCalendarDays, businessDayRange, businessTimeZone, calendarDate, dayStart, displayTimeZone, formatBound, scheduleTime, selectedZoneName, setTimeZone, wallInstant, wallTime, zoneOption } from './time.ts'
import { filtersFromHash, preserveDraftTimes, requestQuery } from '../features/requests/filters.ts'
import { valueLabel } from '../features/usage/labels.ts'
import { usageQuery, readView } from '../features/usage/view.ts'
import { errorMessage } from '../format.ts'
import { sanitizePlaygroundDebug } from '../playground.ts'

afterEach(() => {
  language.value = 'zh-CN'
  setTimeZone('gateway')
})

test('every feature catalog contains a Chinese and English message with the same placeholders', async () => {
  const dir = new URL('./messages/', import.meta.url)
  const placeholders = text => [...text.matchAll(/\{(\w+)\}/g)].map(m => m[1]).sort()
  for (const file of (await readdir(dir)).filter(name => name.endsWith('.ts'))) {
    const module = await import(new URL(file, dir).href)
    const translators = Object.values(module).filter(fn => fn?.catalog)
    assert.ok(translators.length, file)
    for (const t of translators) for (const [key, pair] of Object.entries(t.catalog)) {
      const location = file + '/' + key
      const [zh, en] = pair
      assert.ok(pair.length === 2 && zh.trim() && en.trim(), location)
      assert.doesNotMatch(en, /\p{Script=Han}/u, location)
      assert.deepEqual(placeholders(zh), placeholders(en), location)
      for (const [idx, lang] of ['zh-CN', 'en'].entries()) {
        language.value = lang
        const values = Object.fromEntries(placeholders(zh).map(name => [name, 'Ω']))
        assert.equal(t(key, values), pair[idx].replace(/\{\w+\}/g, 'Ω'), location)
      }
    }
  }
})

test('translations stay reactive without interpreting user-controlled interpolation or upstream errors', () => {
  const text = defineMessages({ item: ['名称 {name}', 'Name {name}'] })
  const raw = '供应商 {name} <em>$&</em>'
  const current = computed(() => text('item', { name: raw }))
  const loginError = Object.assign(new Error('original'), { code: 'invalid_credentials' })
  assert.equal(current.value, '名称 ' + raw)
  assert.equal(errorMessage(loginError), '用户名或密码错误。')
  language.value = 'en'
  assert.equal(current.value, 'Name ' + raw)
  assert.equal(errorMessage(loginError), 'Invalid username or password.')
  assert.equal(loginError.message, 'original')
  assert.equal(errorMessage(Object.assign(new Error(raw), { code: 'unrecognized' })), raw)
  assert.equal(errorMessage(Object.assign(new Error(raw), { code: 'constructor' })), raw)
})

test('debug output hides adjacent data URLs before and after a language change', () => {
  const view = sanitizePlaygroundDebug({ response: 'data:image/png;base64,QUJD'.repeat(2), password: 'fixture' })
  assert.deepEqual(JSON.parse(JSON.stringify(view)), { response: '[媒体二进制已省略]'.repeat(2), password: '[凭据已省略]' })
  language.value = 'en'
  assert.deepEqual(JSON.parse(JSON.stringify(view)), { response: '[Media data omitted]'.repeat(2), password: '[Credentials omitted]' })
})

test('time zones set reporting windows independently of language, quota clocks and linked instants', () => {
  const now = Date.parse('2026-12-21T00:13:20.123Z')
  const view = readView('#/usage?range=7d')
  const expectedStarts = ['2026-12-14T05:00:00.000Z', '2026-12-15T00:00:00.000Z', '2026-12-14T18:15:00.000Z', '2026-12-14T13:30:00.000Z', '2026-12-14T16:00:00.000Z']
  const legacy = '#/requests?from=2026-12-20T10:00'
  const link = '#/requests?from=2026-12-21T00:13:20.123Z&to=2026-12-21T08:14:20.001%2B08:00&end_exclusive=true'
  for (const zone of ['America/New_York', 'UTC', 'Asia/Kathmandu', 'Australia/Adelaide', 'Asia/Shanghai']) {
    assert.equal(setTimeZone(zone), true)
    const time = wallTime(new Date(now).toISOString())
    assert.equal(wallInstant(time), new Date(now).toISOString())
    const params = requestQuery(filtersFromHash(link), 1, 30)
    assert.equal(params.get('from'), '2026-12-21T00:13:20.123Z')
    assert.equal(params.get('to'), '2026-12-21T08:14:20.001+08:00')
    assert.equal(params.get('end_exclusive'), 'true')
    assert.equal(requestQuery(filtersFromHash(legacy), 1, 30).get('from'), '2026-12-20T02:00:00.000Z')
    const query = usageQuery(view, now)
    assert.equal(query.get('from'), expectedStarts.shift())
    assert.equal(query.get('timezone'), displayTimeZone.value)
    language.value = language.value === 'en' ? 'zh-CN' : 'en'
    assert.equal(usageQuery(view, now).toString(), query.toString())
    assert.equal(businessTimeZone, 'Asia/Shanghai')
  }
  assert.equal(setTimeZone('asia/shanghai'), true)
  assert.equal(setTimeZone('bad/zone'), false)
  assert.equal(displayTimeZone.value, 'Asia/Shanghai')
})

test('spring gaps and repeated autumn hours do not silently become a different instant', () => {
  const zone = 'America/New_York'
  setTimeZone(zone)
  const first = '2026-11-01T05:30:00Z', second = '2026-11-01T06:30:00Z'
  assert.equal(wallTime(first), wallTime(second))
  assert.notEqual(formatBound(first), formatBound(second))
  assert.throws(() => wallInstant('2026-02-30T08:30'), RangeError)
  for (const value of ['2026-03-08T02:30', '2026-11-01T01:30']) {
    const filters = filtersFromHash('#/requests')
    filters.from = value
    filters.to = '2026-11-01T04:30:15.020'
    assert.throws(() => wallInstant(value, zone), RangeError)
    preserveDraftTimes(filters, zone)
    setTimeZone('UTC')
    assert.equal(filters.to, '2026-11-01T09:30:15.020Z')
    assert.equal(filters.from, value)
    assert.throws(() => requestQuery(filters, 1, 30), /纽约/)
  }
})

test('literal model and key names are not localized as missing route labels', () => {
  for (const name of ['__none__', '__all__', '__other__', '客户模型']) {
    for (const lang of ['zh-CN', 'en']) {
      language.value = lang
      assert.equal(valueLabel('model', name), name)
      assert.equal(valueLabel('key', name), name)
    }
  }
  assert.equal(valueLabel('route', '__none__'), 'No route')
})

test('calendar days use real local boundaries even if midnight skips or repeats', () => {
  assert.equal(addCalendarDays('2024-02-28', 1), '2024-02-29')
  assert.equal(addCalendarDays('2026-02-29', 1), '')
  for (const [name, date, iso] of [
    ['America/Santiago', '2026-04-05', '2026-04-05T04:00:00.000Z'],
    ['America/Sao_Paulo', '2018-11-04', '2018-11-04T03:00:00.000Z'],
    ['America/Havana', '2026-11-01', '2026-11-01T04:00:00.000Z'],
    ['Asia/Kathmandu', '2026-12-31', '2026-12-30T18:15:00.000Z'],
    ['Asia/Tokyo', '2026-12-31', '2026-12-30T15:00:00.000Z'],
  ]) {
    assert.equal(new Date(dayStart(date, name)).toISOString(), iso)
    assert.equal(calendarDate(dayStart(date, name), name), date)
    assert.notEqual(calendarDate(dayStart(date, name) - 1, name), date)
  }
  assert.ok(Number.isNaN(dayStart('2011-12-30', 'Pacific/Apia')))
  assert.ok(Number.isNaN(dayStart('2026-13-01')))
})

test('the selected city is used consistently and actual jobs keep their instants', () => {
  const now = Date.parse('2026-12-31T06:56:38.333Z')
  setTimeZone('gateway')
  assert.equal(selectedZoneName.value, '上海')
  assert.equal(zoneOption('Asia/Shanghai', now), '上海（UTC+8）')
  assert.equal(scheduleTime(4, 10, now), '04:10')
  assert.equal(formatBound('2026-12-01T16:00:00Z'), '2026/12/02 00:00')
  setTimeZone('Asia/Tokyo')
  assert.equal(selectedZoneName.value, '东京')
  assert.equal(scheduleTime(4, 0, now), '05:00')
  assert.equal(scheduleTime(0, 0, now), '01:00')
  assert.equal(businessDayRange('2026-12-30'), '2026-12-30 01:00 – 12-31 01:00 · 东京')
  setTimeZone('UTC')
  assert.equal(scheduleTime(4, 10, now), '20:10')
  assert.equal(scheduleTime(0, 0, now), '16:00')
  assert.equal(businessDayRange('2026-12-31'), '2026-12-30 16:00 – 12-31 16:00 · UTC')
  language.value = 'en'
  setTimeZone('America/New_York')
  assert.equal(selectedZoneName.value, 'New York')
  assert.equal(zoneOption('America/New_York', now), 'New York (UTC-5)')
  assert.equal(scheduleTime(4, 0, now), '15:00')
  assert.equal(scheduleTime(4, 0, Date.parse('2026-07-01T02:00:00Z')), '16:00')
  assert.equal(businessDayRange('bad-date'), '—')
  assert.match(zoneOption('America/St_Johns', Date.parse('2026-03-08T05:20:00Z')), /UTC-3:30/)
  assert.match(zoneOption('America/St_Johns', Date.parse('2026-03-08T05:40:00Z')), /UTC-2:30/)
  assert.ok(setTimeZone('US/Eastern'))
  assert.equal(selectedZoneName.value, 'New York')
})

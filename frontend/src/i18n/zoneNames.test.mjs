import assert from 'node:assert/strict'
import test, { afterEach } from 'node:test'
import { language } from './core.ts'
import { zoneName } from './zoneNames.ts'
import { zoneOption } from './time.ts'

afterEach(() => { language.value = 'zh-CN' })

test('every suggested zone has a distinct place name in each language, including zones sharing an offset', () => {
  const now = Date.UTC(2026, 0, 10)
  const zones = Intl.supportedValuesOf('timeZone')
  for (const lang of ['zh-CN', 'en']) {
    language.value = lang
    const names = new Map()
    for (const id of zones) {
      const name = zoneName(id)
      const label = zoneOption(id, now)
      if (lang === 'zh-CN') {
        assert.match(name, /^\p{Script=Han}+$/u, id)
        assert.doesNotMatch(name, /时间|时区/, id)
        assert.match(label, /^\p{Script=Han}+（UTC[+\d:-]*）$/u, id)
      } else {
        assert.match(name, /[A-Za-z]/, id)
        assert.doesNotMatch(label, /[\p{Script=Han}_]/u, id)
        assert.match(label, / \(UTC[+\d:-]*\)$/, id)
      }
      assert.ok(!names.has(name), `${id} and ${names.get(name)} both display as ${name}`)
      names.set(name, id)
    }
  }
})

test('alternate IANA spellings and nested names work independently of the installed ICU version', () => {
  for (const [ids, zh, en] of [
    [['Asia/Calcutta', 'Asia/Kolkata'], '加尔各答', 'Kolkata'],
    [['Asia/Saigon', 'Asia/Ho_Chi_Minh'], '胡志明市', 'Ho Chi Minh'],
    [['Asia/Katmandu', 'Asia/Kathmandu'], '加德满都', 'Kathmandu'],
    [['Europe/Kiev', 'Europe/Kyiv'], '基辅', 'Kyiv'],
    [['Africa/Asmera', 'Africa/Asmara'], '阿斯马拉', 'Asmara'],
    [['America/Godthab', 'America/Nuuk'], '努克', 'Nuuk'],
    [['Pacific/Truk', 'Pacific/Chuuk'], '楚克', 'Chuuk'],
    [['America/Argentina/Buenos_Aires', 'America/Buenos_Aires'], '布宜诺斯艾利斯', 'Buenos Aires'],
    [['America/North_Dakota/Center'], '北达科他州森特', 'Center, North Dakota'],
    [['America/Coyhaique'], '科伊艾克', 'Coyhaique'],
    [['Antarctica/DumontDUrville'], '迪蒙迪维尔站', "Dumont d'Urville"],
    [['US/Eastern', 'America/New_York'], '纽约', 'New York'],
  ]) {
    for (const id of ids) {
      language.value = 'zh-CN'
      assert.equal(zoneName(id), zh, id)
      language.value = 'en'
      assert.equal(zoneName(id), en, id)
    }
  }
})

test('fixed offsets retain their sign conventions and never get a second offset', () => {
  for (const lang of ['zh-CN', 'en']) {
    language.value = lang
    for (const [id, expected] of [
      ['UTC', 'UTC'], ['Etc/UTC', 'UTC'], ['Etc/GMT+0', 'UTC'],
      ['Etc/GMT+5', 'UTC-5'], ['Etc/GMT-4', 'UTC+4'],
      ['+05:45', 'UTC+05:45'], ['-03:30', 'UTC-03:30'],
    ]) {
      assert.equal(zoneName(id), expected)
      assert.equal(zoneOption(id, Date.UTC(2026, 0, 10)), expected)
    }
  }
})

test('an unknown city does not leak English into Chinese labels', () => {
  assert.equal(zoneName('Example/Future_City'), '其他时区')
  language.value = 'en'
  assert.equal(zoneName('Example/Future_City'), 'Future City')
})

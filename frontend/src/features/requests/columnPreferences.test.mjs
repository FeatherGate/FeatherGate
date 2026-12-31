import assert from 'node:assert/strict'
import test, { afterEach } from 'node:test'
import { savePreference, storageUnavailable } from '../../i18n/core.ts'
import { defaultSelection, fields } from './columns.ts'

const key = 'gateway.console.requestColumns'
let page = 0
const reload = () => import('./columnPreferences.ts?page=' + ++page)

function mockStorage(raw) {
  const data = new Map([[key, raw]])
  globalThis.window = { localStorage: {
    getItem: name => data.get(name) ?? null,
    setItem: (name, value) => data.set(name, value),
  } }
  return data
}

afterEach(() => {
  delete globalThis.window
  storageUnavailable.value = false
})

test('missing, malformed and empty column selections use defaults without writing on read', async () => {
  const empty = Object.fromEntries(fields.map(({ id }) => [id, false]))
  for (const raw of [null, '{', 'null', 'false', '[]', JSON.stringify(empty)]) {
    const data = mockStorage(raw)
    assert.deepEqual((await reload()).columnSelection.value, defaultSelection())
    assert.equal(data.get(key), raw)
  }
})

test('only recognized booleans survive, new fields use defaults and reset persists', async () => {
  const data = mockStorage(JSON.stringify({ time: false, tps: true, result: 0, source: 'false', query: 'discard' }))
  const { columnSelection, setColumn, resetColumns } = await reload()
  const expected = { ...defaultSelection(), time: false, tps: true }
  assert.deepEqual(columnSelection.value, expected)
  setColumn('ttft', false)
  expected.ttft = false
  assert.deepEqual(JSON.parse(data.get(key)), expected)
  assert.deepEqual((await reload()).columnSelection.value, expected)
  resetColumns()
  assert.deepEqual(columnSelection.value, defaultSelection())
  assert.deepEqual((await reload()).columnSelection.value, defaultSelection())
})

test('any individual field may remain visible, but hiding the last one has no effect', async () => {
  mockStorage()
  const { setColumn, columnSelection } = await reload()
  for (const { id } of fields) {
    setColumn(id, true)
    for (const other of fields) if (other.id !== id) setColumn(other.id, false)
    setColumn(id, false)
    assert.deepEqual(fields.filter(field => columnSelection.value[field.id]).map(field => field.id), [id])
  }
  assert.deepEqual((await reload()).columnSelection.value, columnSelection.value)
})

test('blocked storage still allows in-memory changes and exposes the warning', async () => {
  globalThis.window = { get localStorage() { throw new Error('blocked') } }
  const { setColumn, columnSelection, columnSaveFailed, resetColumns } = await reload()
  assert.deepEqual(columnSelection.value, defaultSelection())
  setColumn('time', false)
  assert.equal(columnSelection.value.time, false)
  assert.equal(columnSaveFailed.value, true)
  assert.equal(storageUnavailable.value, false)
  resetColumns()
  assert.deepEqual(columnSelection.value, defaultSelection())
  assert.equal(columnSaveFailed.value, true)
  assert.equal(storageUnavailable.value, false)
})

test('only a successful column save clears its warning, independent of other preferences', async () => {
  const data = mockStorage()
  const { setColumn, columnSelection, columnSaveFailed, resetColumns } = await reload()
  const save = window.localStorage.setItem
  window.localStorage.setItem = () => { throw new Error('quota') }
  savePreference('gateway.console.language', 'en')
  assert.equal(storageUnavailable.value, true)
  assert.equal(columnSaveFailed.value, false)
  setColumn('time', false)
  assert.equal(columnSaveFailed.value, true)

  window.localStorage.setItem = save
  savePreference('gateway.console.timeZone', 'UTC')
  assert.equal(columnSaveFailed.value, true)
  setColumn('tps', true)
  assert.equal(columnSaveFailed.value, false)
  assert.deepEqual(JSON.parse(data.get(key)), { ...defaultSelection(), time: false, tps: true })
  assert.equal(storageUnavailable.value, true)

  window.localStorage.setItem = () => { throw new Error('quota') }
  setColumn('ttft', false)
  assert.equal(columnSaveFailed.value, true)
  window.localStorage.setItem = save
  resetColumns()
  assert.equal(columnSaveFailed.value, false)
  assert.deepEqual(columnSelection.value, defaultSelection())
  assert.deepEqual(JSON.parse(data.get(key)), defaultSelection())
})

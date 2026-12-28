import assert from 'node:assert/strict'
import test from 'node:test'
import { effectScope } from 'vue'
import { forgetRecords, merged, outcome, reload, useRecords } from './editor.ts'

// A page and a gateway whose requests are stored, and answered, in any order. Whatever the order, a
// row that can be edited must show, in every field, a state no older than what was known here.
function randomNumbers(seed) {
  let state = seed
  return () => {
    state = (state + 0x6d2b79f5) | 0
    let t = Math.imul(state ^ (state >>> 15), 1 | state)
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296
  }
}

const flush = () => new Promise(done => setImmediate(done))
const refusal = status => Object.assign(new Error('refused'), { status, code: status === 409 ? 'config_conflict' : '' })

async function play(seed, { steps = 60, readFails = 0.3 } = {}) {
  forgetRecords()
  const random = randomNumbers(seed)
  const pick = items => items[Math.floor(random() * items.length)]
  const trace = []
  let now = 0
  // Every state each record ever had, the last one being current; null once it was deleted. `value`
  // is what a save changes, and the revision covers. `detail` changes on its own, up or down.
  const history = new Map()
  const state = id => history.get(id).at(-1)
  const store = (id, values) => history.get(id).push(values && { ...state(id), ...values, revision: `r${values.value ?? state(id).value}` })
  const create = () => {
    const id = history.size + 1
    history.set(id, [{ id, value: 0, detail: 0, revision: 'r0' }])
    return id
  }
  create()
  create()

  // Requests under way: first the gateway acts, then its answer arrives.
  let wire = []
  const send = (name, act) => new Promise((resolve, reject) => {
    wire.push({ name, act: () => {
      try { return [resolve, act()] } catch (reason) { return [reject, reason] }
    } })
  })
  const advance = item => {
    if (item.answer) {
      wire = wire.filter(other => other !== item)
      trace.push(`answered ${item.name}`)
      item.answer[0](item.answer[1])
    } else {
      item.answer = item.act()
      trace.push(`stored ${item.name}`)
    }
  }

  // What the page must know by now, kept apart from what it says: the oldest state of each field
  // that may be shown, the writes without an answer, and the records to be read again, since when.
  const known = { value: new Map(), detail: new Map() }
  const learn = (field, id, index) => known[field].set(id, Math.max(known[field].get(id) ?? 0, index))
  const unanswered = new Set(), unread = new Map(), removed = new Set()
  let page = null, scope = null, answered = false, detailing = false, shown = new Set(), latest = null, started = 0, missing = null
  let listed = false, failed = 0
  const show = () => {
    scope?.stop()
    scope = effectScope()
    answered = false
    listed = false
    failed = 0
    latest = null
    shown = new Set()
    const mine = scope
    page = scope.run(() => useRecords('records', (_, list) => {
      const began = now, own = ++started
      return [
        send('list', () => {
          if (random() < readFails) throw refusal(503)
          return [...history].map(([id, states]) => [id, states.length - 1])
        }).then(indexes => {
          if (scope === mine) {
            answered = true
            if (began >= (latest?.began ?? 0)) latest = { began, indexes }
          }
          const items = indexes.map(([id, index]) => history.get(id)[index]).filter(Boolean)
          for (const [id, since] of unread) if (since <= began) unread.delete(id)
          list(items)
          // The latest list is shown whole, whatever becomes of the other requests or of later lists.
          if (scope === mine && own === started) {
            listed = true
            missing ??= items.find(({ id }) => !removed.has(id) && !page.rows.value.some(row => row.id === id)) ?? null
          }
        }, reason => {
          if (scope === mine && own === started) failed = own
          throw reason
        }),
        send('others', () => { if (random() < readFails) throw refusal(503) }),
      ]
    }))
    trace.push('page opened')
    void page.load()
  }
  const leave = () => {
    scope?.stop()
    scope = page = null
    trace.push('page left')
  }
  // The next session starts from what it reads, while writes of the last one go on.
  const signIn = () => {
    leave()
    forgetRecords()
    known.value.clear()
    known.detail.clear()
    unanswered.clear()
    unread.clear()
    trace.push('signed in again')
    show()
  }

  // What a write does, and how it may go wrong. Without a clear answer, the record is to be read.
  const write = async (name, id, act) => {
    const fate = random(), own = { id } // another session may write the same record
    unanswered.add(own)
    try {
      return await send(name, () => {
        if (fate < 0.1) throw refusal(400)
        const answer = act()
        if (fate < 0.2) throw new TypeError('connection lost')
        return answer
      })
    } catch (reason) {
      if (reason instanceof TypeError || reason.status === 409) unread.set(id, now)
      throw reason
    } finally { unanswered.delete(own) }
  }
  const patch = (row, value) => () => {
    if (!state(row.id)) throw refusal(404)
    if (state(row.id).revision !== row.revision) throw refusal(409)
    store(row.id, { value })
    return [state(row.id), history.get(row.id).length - 1]
  }
  // As with what a provider counts: the row knows better than the answer to a save.
  const keepDetail = (row, saved) => (row ? { ...saved, detail: row.detail } : saved)

  const check = () => {
    assert.equal(missing, null, `record ${missing?.id} was read but is not listed`)
    if (!page) return
    const rows = page.rows.value
    assert.equal(new Set(rows.map(row => row.id)).size, rows.length, 'a record is listed twice')
    // Before the first list is shown, a failed refresh makes the best available earlier
    // answer visible. Check it even if it arrived after the failure or the page already has writes.
    if (!listed && latest && failed === started) {
      listed = true
      for (const [id, index] of latest.indexes) {
        if (history.get(id)[index] && !removed.has(id)) assert.ok(rows.some(row => row.id === id), `record ${id} missing from the first fallback list`)
      }
    }
    for (const id of shown) {
      if (rows.some(row => row.id === id)) continue
      const end = history.get(id).indexOf(null)
      assert.ok(end >= 0, `record ${id} is gone, though it was never deleted`)
      learn('value', id, end)
    }
    shown = new Set(rows.map(row => row.id))
    for (const row of rows) {
      const states = history.get(row.id), from = known.value.get(row.id) ?? 0
      assert.ok(!removed.has(row.id), `record ${row.id} came back after it was deleted here`)
      if (page.locked(row.id)) continue
      assert.ok(states[from] !== null, `deleted record ${row.id} came back`)
      assert.ok(![...unanswered].some(({ id }) => id === row.id), `record ${row.id} can be edited while it is written`)
      assert.ok(!unread.has(row.id), `record ${row.id} can be edited, though it has to be read again`)
      for (const field of ['value', 'detail']) {
        const since = known[field].get(row.id) ?? 0
        const index = states.findIndex((item, at) => at >= since && item?.[field] === row[field])
        assert.ok(index >= 0, `record ${row.id} shows ${field} ${row[field]}, though ${states[since]?.[field]} was known`)
        learn(field, row.id, index)
      }
      assert.equal(row.revision, `r${row.value}`)
    }
  }

  const free = () => page && pick(page.rows.value.filter(row => !page.locked(row.id)))
  const actions = {
    advance: () => wire.length && advance(pick(wire)),
    open: show,
    leave,
    signIn,
    read: () => page && void page.load(),
    edit: () => {
      const row = free(), own = page
      if (!row) return
      own.open(row)
      trace.push(`edit ${row.id} of ${row.revision}`)
      void own.submit('x', () => write(`edit ${row.id}`, row.id, patch(row, pick([0, 1, 2, 3])))).then(saved => {
        if (!saved) return
        learn('value', row.id, saved.answer[1])
        saved.adopt(saved.answer[0], keepDetail)
        return own.load('saved')
      })
      if (random() < 0.5) own.close()
    },
    move: () => {
      const row = free(), own = page
      if (!row) return
      void own.hold(row, 'x', 'reorder', async adopt => {
        const [saved, index] = await write(`move ${row.id}`, row.id, patch(row, pick([0, 1, 2, 3])))
        learn('value', row.id, index)
        adopt(saved, keepDetail)
        void own.load('moved')
      })
    },
    create: () => {
      if (!page || history.size > 5) return
      const own = page
      own.open(null)
      void own.submit('x', () => write('create', 0, () => state(create()))).then(saved => {
        if (!saved) return
        saved.adopt(saved.answer, (row, answer) => row ?? answer)
        return own.load('saved')
      })
    },
    remove: () => {
      const row = free()
      if (!row) return
      void page.discard(row, 'x', async () => {
        await write(`remove ${row.id}`, row.id, () => { store(row.id, null) })
        removed.add(row.id)
      })
    },
    // Another page changes something the revision does not cover. It may have to read the list again.
    detail: () => {
      const id = pick([...shown].filter(state))
      if (!id || detailing) return
      detailing = true
      const told = outcome('records')
      void send(`detail ${id}`, () => {
        if (!state(id)) throw refusal(404)
        store(id, { detail: pick([0, 1, 2, 3]) })
        return [state(id).detail, history.get(id).length - 1]
      }).then(([detail, index]) => {
        learn('detail', id, index)
        if (!told(row => row.id === id ? merged(row, { detail }) : row)) return reload('records')
      }, () => {}).finally(() => { detailing = false })
    },
    elsewhere: () => {
      const id = pick([...history.keys()].filter(state))
      if (!id) return
      store(id, pick([null, { value: pick([0, 1, 2, 3]) }, { value: pick([0, 1, 2, 3]) }, { detail: pick([0, 1, 2, 3]) }, { detail: pick([0, 1, 2, 3]) }]))
      trace.push(`${id} changed elsewhere to ${JSON.stringify(state(id))}`)
    },
  }
  const odds = [...Array(12).fill('advance'), 'open', 'open', 'leave', 'signIn', 'read', 'edit', 'edit', 'edit', 'move', 'create', 'remove', 'detail', 'detail', 'elsewhere', 'elsewhere']
  const step = async act => {
    now += 1
    act()
    await flush()
    check()
  }

  try {
    await step(show)
    for (let count = 0; count < steps; count += 1) await step(actions[pick(odds)])
    while (wire.length) await step(() => advance(pick(wire)))
    // A list that arrived is not thrown away because a later one failed.
    if (page && answered) for (const [id, states] of history) if (id < 3 && !states.includes(null)) assert.ok(shown.has(id), `record ${id} is not listed`)
    // Unless the page says otherwise, it shows what was read last, or something newer.
    if (page && latest && !page.loadError.value) {
      for (const [id, index] of latest.indexes) if (history.get(id)[index] && !history.get(id).includes(null)) assert.ok(shown.has(id), `record ${id} is not listed`)
      for (const row of page.rows.value) {
        assert.ok(!page.locked(row.id), `record ${row.id} stays locked`)
        const since = latest.indexes.find(([id]) => id === row.id)?.[1] ?? 0
        for (const field of ['value', 'detail']) assert.ok(history.get(row.id).some((item, at) => at >= since && item?.[field] === row[field]), `record ${row.id} still shows ${field} ${row[field]}`)
      }
    }
    // Once the list can be read, everything is as stored and can be edited.
    if (!page) await step(show)
    readFails = 0
    await step(() => void page.load())
    while (wire.length) await step(() => advance(wire[0]))
    assert.deepEqual(page.rows.value, [...history.keys()].map(state).filter(Boolean))
    assert.deepEqual(page.rows.value.filter(row => page.locked(row.id)), [])
    assert.equal(page.loading.value, false)
  } catch (reason) {
    throw new Error(`seed ${seed}: ${reason.message}\n  ${trace.join('\n  ')}`)
  } finally { scope?.stop() }
}

test('whatever order answers arrive in, no row goes back to a state older than one already known', async () => {
  for (let seed = 1; seed <= Number(process.env.SEEDS ?? 1000); seed += 1) await play(seed)
})

test('of the lists overtaken by a read that failed, only one is shown', async () => {
  forgetRecords()
  const asked = []
  const scope = effectScope()
  const page = scope.run(() => useRecords('records', (_, list) => [new Promise((resolve, reject) => asked.push({ resolve, reject })).then(list)]))
  for (let count = 0; count < 3; count += 1) void page.load()
  const first = [{ id: 1, revision: 'new' }, { id: 3, revision: 'extra' }]
  asked[0].resolve(structuredClone(first))
  asked[2].reject(new Error('unavailable'))
  await flush()
  assert.equal(page.rows.value[0].revision, 'new')
  assert.deepEqual(page.rows.value, first)
  // Asked for later, and yet it may have been read before.
  asked[1].resolve([{ id: 1, revision: 'old' }])
  await flush()
  assert.equal(page.rows.value[0].revision, 'new')
  assert.deepEqual(page.rows.value, first)
  assert.equal(page.loadError.value, 'unavailable')
  scope.stop()
})

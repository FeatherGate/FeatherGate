// The console fits the Go server, the export and scripts/verify-rollback.py. Run: npm run test:build
import assert from 'node:assert/strict'
import { execFile, spawn } from 'node:child_process'
import { promisify } from 'node:util'
import { once } from 'node:events'
import { link, mkdir, mkdtemp, readdir, readFile, rm, symlink, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { basename, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import fs from 'node:fs'
import { syncBuiltinESMExports } from 'node:module'
import { after, test } from 'node:test'
import { emitConsole, renderConsole } from './build-console.mjs'

const scratch = await mkdtemp(join(tmpdir(), 'gateway-console-'))
after(() => rm(scratch, { recursive: true, force: true }))

test('web/dist holds the build of the current source', async () => {
  const files = await renderConsole()
  for (const [name, data] of files) assert.equal(await readFile(new URL(`../web/dist/${name}`, import.meta.url), 'utf8') === data, true, name)
  assert.deepEqual((await readdir(new URL('../web/dist', import.meta.url), { recursive: true, withFileTypes: true })).filter(entry => entry.isFile()).length, files.size)
})

test('the console is one page with one script and one style sheet', async () => {
  const files = await renderConsole()
  const names = [...files.keys()]
  assert.equal(names.length, 3)
  const html = files.get('index.html')
  // Same expression as scripts/verify-rollback.py.
  const assets = [...new Set(html.match(/\/[A-Za-z0-9_/-]+\/index-[\w-]+\.(?:js|css)/g))].map(name => name.slice(1))
  assert.deepEqual(assets.toSorted(), names.filter(name => name !== 'index.html').toSorted())
  assert.doesNotMatch(html, /modulepreload/)
  assert.match(html, /<title>FeatherGate 管理控制台<\/title>/)
  for (const icon of ['favicon.svg', 'favicon.ico', 'apple-touch-icon.png']) {
    assert.ok(html.includes(`href="/${icon}"`))
  }
  const script = files.get(assets.find(name => name.endsWith('.js')))
  assert.ok(script.includes('https://api.example.invalid/v1'))
  assert.ok(script.includes('server'))
  assert.ok(script.includes('在 {machine} 本机执行'))
  assert.ok(script.includes('Run these commands on {machine}'))
})

test('the console takes the preset host and machine label', async () => {
  const script = [...await renderConsole({ api: 'api.custom.invalid', machine: 'box1' })].find(([name]) => name.endsWith('.js'))[1]
  assert.ok(script.includes('https://api.custom.invalid/v1'))
  assert.ok(script.includes('box1'))
  assert.ok(script.includes('在 {machine} 本机执行'))
  assert.ok(script.includes('Run these commands on {machine}'))
  assert.doesNotMatch(script, /example\.invalid/)
})

test('custom exports include the Go icon package and preserve its binary assets', async () => {
  const out = join(scratch, 'custom')
  const builder = fileURLToPath(new URL('../scripts/build-frontend.mjs', import.meta.url))
  await promisify(execFile)(process.execPath, [builder, '--export', out], {
    env: { ...process.env, GATEWAY_PRESET_HOST: 'api.custom.invalid', GATEWAY_BUILD_ADMIN_HOST: 'admin.custom.invalid', GATEWAY_BUILD_LABEL: 'box1' },
  })
  for (const file of ['LICENSE', 'THIRD_PARTY_NOTICES.md']) {
    assert.deepEqual(await readFile(join(out, file)), await readFile(new URL('../' + file, import.meta.url)))
  }
  const brand = join(out, 'assets/brand')
  const names = ['apple-touch-icon.png', 'embed.go', 'favicon.ico', 'favicon.svg']
  assert.deepEqual((await readdir(brand)).sort(), names)
  for (const name of names) {
    assert.deepEqual(await readFile(join(brand, name)), await readFile(new URL(`../assets/brand/${name}`, import.meta.url)))
  }
  emitConsole(join(out, 'web/dist'), await renderConsole({ api: 'api.custom.invalid', machine: 'box1' }), true)
})

test('export presets reject invalid hosts and machine labels before bundling', async () => {
  await assert.rejects(renderConsole({ api: 'https://custom.invalid/path' }), /Expected a DNS host/)
  await assert.rejects(renderConsole({ machine: 'test server' }), /Invalid machine label/)
})

test('writing a build replaces old assets and refuses a directory holding anything else', async () => {
  const dest = join(scratch, 'console')
  emitConsole(dest, new Map([['index.html', 'old'], ['assets/index-old.js', 'old']]))
  const files = new Map([['index.html', 'new'], ['assets/index-new.js', 'new']])
  assert.throws(() => emitConsole(dest, files, true), /differ from the build/)
  emitConsole(dest, files)
  emitConsole(dest, files, true)
  assert.deepEqual(await readdir(join(dest, 'assets')), ['index-new.js'])
  await writeFile(join(dest, 'notes.txt'), 'keep me')
  assert.throws(() => emitConsole(dest, files), /Unexpected files/)
})

test('writing a build leaves files that share its old content alone', async () => {
  const [shipped, dest] = [join(scratch, 'shipped'), join(scratch, 'linked')]
  emitConsole(shipped, new Map([['index.html', 'shipped'], ['assets/index-a.js', 'shipped']]))
  await mkdir(join(dest, 'assets'), { recursive: true })
  for (const name of ['index.html', 'assets/index-a.js']) await link(join(shipped, name), join(dest, name))
  emitConsole(dest, new Map([['index.html', 'new'], ['assets/index-a.js', 'new']]))
  assert.equal(await readFile(join(dest, 'index.html'), 'utf8'), 'new')
  for (const name of ['index.html', 'assets/index-a.js']) assert.equal(await readFile(join(shipped, name), 'utf8'), 'shipped')
})

test('writing a build survives an old asset whose name differs only in case', async () => {
  const dest = join(scratch, 'case')
  emitConsole(dest, new Map([['index.html', ''], ['assets/index-abc.js', 'old']]))
  const files = new Map([['index.html', ''], ['assets/index-ABC.js', 'new']])
  emitConsole(dest, files)
  emitConsole(dest, files, true)
})

test('a build that cannot replace a locked file leaves the old one complete', { skip: process.platform !== 'win32' && 'files are only locked on Windows' }, async () => {
  const dest = join(scratch, 'locked')
  const old = new Map([['index.html', 'old'], ['assets/index-old.js', 'old'], ['assets/index-old.css', 'old']])
  const files = new Map([['index.html', 'new'], ['assets/index-new.js', 'new'], ['assets/index-new.css', 'new']])
  emitConsole(dest, old)
  // Shared for reading and writing but not for deletion, which Node cannot ask for itself.
  const holder = spawn('pwsh', ['-NoProfile', '-Command', "$file = [IO.File]::Open($env:LOCKED, 'Open', 'Read', 'ReadWrite'); 'locked'; [Console]::In.ReadLine()"], { env: { ...process.env, LOCKED: join(dest, 'index.html') }, stdio: ['pipe', 'pipe', 'inherit'] })
  try {
    assert.match(String((await once(holder.stdout, 'data'))[0]), /locked/)
    assert.throws(() => emitConsole(dest, files), /EPERM|EACCES|EBUSY/)
    emitConsole(dest, old, true)
  } finally {
    holder.stdin.end('\n')
    await once(holder, 'exit')
  }
  emitConsole(dest, files)
  emitConsole(dest, files, true)
  assert.deepEqual((await readdir(scratch)).filter(name => name.startsWith('locked')), ['locked'])
})

// Runs `during` around each directory rename of a build, where another process could interfere.
function buildWith(t, dest, files, during) {
  const rename = fs.renameSync
  t.mock.method(fs, 'renameSync', (from, to) => during(basename(from), () => rename(from, to)))
  syncBuiltinESMExports()
  try { emitConsole(dest, files) } finally { t.mock.restoreAll(); syncBuiltinESMExports() }
}

test('a file added while a build is running is kept, and the build fails', async t => {
  const dest = join(scratch, 'added')
  const old = new Map([['index.html', 'old']])
  emitConsole(dest, old)
  assert.throws(() => buildWith(t, dest, new Map([['index.html', 'new']]), (from, rename) => {
    if (from === 'added') fs.writeFileSync(join(dest, 'notes.txt'), 'keep me')
    rename()
  }), /changed during the build/)
  assert.deepEqual([await readFile(join(dest, 'index.html'), 'utf8'), await readFile(join(dest, 'notes.txt'), 'utf8')], ['old', 'keep me'])
  assert.deepEqual((await readdir(scratch)).filter(name => name.startsWith('added')), ['added'])
})

test('a build that cannot put the old one back keeps it and says where', async t => {
  const dest = join(scratch, 'taken')
  emitConsole(dest, new Map([['index.html', 'old']]))
  let failure
  assert.throws(() => buildWith(t, dest, new Map([['index.html', 'new']]), (from, rename) => {
    // Someone else creates the directory between the two renames.
    if (from === 'new') { fs.mkdirSync(dest); fs.writeFileSync(join(dest, 'theirs.txt'), 'keep me') }
    rename()
  }), error => { failure = error; return /could not be put back/.test(error.message) })
  const kept = failure.message.slice(failure.message.indexOf(dest))
  assert.equal(await readFile(join(kept, 'index.html'), 'utf8'), 'old')
  assert.deepEqual(await readdir(dest), ['theirs.txt'])
})

test('a first build that fails leaves nothing behind', async t => {
  const dest = join(scratch, 'first')
  assert.throws(() => buildWith(t, dest, new Map([['index.html', 'new']]), () => { throw Error('synthetic failure') }), /synthetic failure/)
  assert.deepEqual((await readdir(scratch)).filter(name => name.startsWith('first')), [])
})

test('a linked directory inside the checkout is refused and stays unchanged', async () => {
  const outside = join(scratch, 'outside')
  emitConsole(join(outside, 'console'), new Map([['index.html', 'outside'], ['assets/index-old.js', 'outside']]))
  const build = fileURLToPath(new URL('../build', import.meta.url))
  const linked = join(build, basename(scratch))
  await mkdir(build, { recursive: true })
  await symlink(outside, linked, 'junction')
  try {
    assert.throws(() => emitConsole(join(linked, 'console'), new Map([['index.html', 'new']])), /through a link/)
    assert.equal(await readFile(join(outside, 'console/index.html'), 'utf8'), 'outside')
    assert.deepEqual(await readdir(join(outside, 'console/assets')), ['index-old.js'])
  } finally {
    await rm(linked)
  }
})

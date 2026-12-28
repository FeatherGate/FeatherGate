import { test } from 'node:test'
import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { copyFileSync, mkdirSync, mkdtempSync, rmSync, symlinkSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { tmpdir } from 'node:os'

test('source check scans an unpacked tree independently of Git', t => {
  const root = mkdtempSync(join(tmpdir(), 'fg-source-'))
  t.after(() => rmSync(root, { recursive: true, force: true }))
  const dir = join(root, 'scripts')
  mkdirSync(dir)
  const file = join(dir, 'check-secrets.mjs')
  copyFileSync(new URL('./check-secrets.mjs', import.meta.url), file)
  const invoke = (...args) => spawnSync(process.execPath, [file, ...args], { cwd: root, encoding: 'utf8' })
  const help = invoke('--help')
  assert.equal(help.status, 0)
  assert.match(help.stdout, /--source/)
  const mixed = invoke('--history', '--source')
  assert.equal(mixed.status, 2)
  assert.ok(!mixed.stderr.includes(root))
  const scan = () => invoke('--source')
  writeFileSync(join(root, 'client.go'), '"/users/me/balance" "https://api.example.invalid/users/42/profile" "https://example.invalid/home/user"')
  const clean = scan()
  assert.equal(clean.status, 0, clean.stderr)
  assert.equal(JSON.parse(clean.stdout).scope, 'source-archive')

  for (const name of ['.git', 'node_modules', 'data']) mkdirSync(join(root, name))
  for (const name of ['settings.sqlite-wal', 'config.db.before-restore-123', '.env.local', 'AGENTS.md']) {
    writeFileSync(join(root, name), '')
  }
  if (process.platform !== 'win32') symlinkSync(root, join(root, 'loop'))
  const marker = 'fixture-local-only'
  writeFileSync(join(root, 'source.txt'), [
    ['C:', 'Users', marker, 'folder'].join('\\'),
    ['C:', 'users', marker + ' name', 'folder'].join('\\'),
    ['C:', 'Users', marker].join('/'),
    ['file://', 'Users', marker].join('/'),
    ['', 'home', marker, 'folder'].join('/'),
    ['', 'mnt', 'c', 'Users', marker, 'folder'].join('/'),
    ['', 'Users', marker, 'folder'].join('/'),
    'sk-' + 'z'.repeat(40)
  ].join('\n'))
  const result = scan()
  assert.equal(result.status, 1)
  assert.equal(result.stdout.includes(marker), false)
  const { findings } = JSON.parse(result.stdout)
  assert.equal(findings.filter(f => f.rule === 'local-workspace-path').length, 7)
  assert.equal(findings.filter(f => f.rule === 'provider-key').length, 1)
  for (const name of ['.git', 'node_modules', 'data', 'settings.sqlite-wal',
    'config.db.before-restore-123', '.env.local', 'AGENTS.md']) {
    assert.ok(findings.some(f => f.file === name), name)
  }
  if (process.platform !== 'win32') assert.ok(findings.some(f => f.file === 'loop'))
})

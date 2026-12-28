import { execFileSync } from 'node:child_process'
import { createHash } from 'node:crypto'
import { readFileSync, readdirSync } from 'node:fs'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'

const root = fileURLToPath(new URL('..', import.meta.url))
const git = args => execFileSync('git', args, { cwd: root, maxBuffer: 64 * 1024 * 1024 })
const mode = process.argv[2]
const usage = 'Usage: node scripts/check-secrets.mjs [--source | --history]'
if (mode === '--help' && process.argv.length === 3) {
  console.log(usage)
  console.log('Default: staged files. --source: freshly unpacked source. --history: reachable Git blobs.')
  process.exit(0)
}
if (process.argv.length > 3 || (mode !== undefined && !['--source', '--history'].includes(mode))) {
  console.error(usage)
  process.exit(2)
}
const historical = mode === '--history'
const sourceTree = mode === '--source'
const fixtures = new Set([
  'internal/app/config_import_test.go:E45C445B1EF6E1FFA8EEB6A1D3F96A5820806866E4170C486058E904F7F8B00A',
  'internal/app/config_import_test.go:1EC361C4DC2726DC09A41F1971BB1165116AF4689DA0DBFE6AC95716969A0FCD',
  'internal/app/config_import_test.go:BEC05A47F1244168498198A2CD2736A385FC3E706925D4C5C4BD6EA05AC7CC01',
  'internal/app/playground_logging_test.go:A352C2DFC75FE95490D3D02E67CB0319EC618E2834DE545C5D3DF9121C72A7FC',
  'internal/app/provider_error_diagnostics_test.go:EED541A97A149730ACAF40217CAE7C864C8770C32C4EEC75859B267E44074270',
  'internal/app/requirements_regression_test.go:E7D60F0D6EEA7BC4B388EE441490C175C61F62B608BBB879BC3DE6B43418A580',
  'internal/app/chat_resource_handlers_test.go:6B49DF99D1BBBE75CF27E46B95C057802AFE18C49D98371F6C261D72CA8892D7',
  'internal/app/key_reasoning_flow_test.go:216BB24B7EBD4169BBC25945460525A480765386C6F638A0BC8CAF51B2843792',
  'internal/app/key_reasoning_flow_test.go:878C8E6095218F96AA90558BBE0FD3480DBFDAB9BBE597C98BA079AB4D81F58A',
  'internal/app/key_reasoning_flow_test.go:9EF9FE647981BB3A3B8A62D037C45CEBB7B8C6F9D9534A320EFEC4B0760C4BC4',
  'internal/app/key_reasoning_flow_test.go:CAE7A751C5AA9A6E51508840D3BFB74799AD0EB28BFC0F7D169FD170C2151F4C',
  'internal/app/key_reasoning_store_test.go:036E09AB7B31EDDB1C7E6D83E789ADE6E3787C00E9D5C8339466722AA9E430A9',
  'internal/app/native_responses_handler_test.go:2B5930E1E2C857CA816871225B6EBEAB64BA1BFDEEDBD3478FD8BE7F5F0AC95A',
  'internal/app/playground_sse_test.go:007AC9E0696E4411BA69FF08E59179619AF2315B4EEA63CB0AB2925360D203F2',
  'internal/app/reasoning_fallback_test.go:D6A6F33CB802E341FA9AD68204B71D71E54C3F1C0881A5C354282A71C7010D72',
])
// Exact-line hashes above are reviewed synthetic regression fixtures, not path-wide exclusions.
const rules = [
  ['private-key', /-----BEGIN (?:RSA |EC |OPENSSH |DSA |ENCRYPTED )?PRIVATE KEY-----/g],
  ['github-token', /\b(?:gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{35,})\b/g],
  ['provider-key', /\b(?:sk-(?:proj-|ant-api\d\d-)?[A-Za-z0-9_-]{32,}|AIza[A-Za-z0-9_-]{30,})\b/g],
  ['credentialed-url', /https?:\/\/[^\s<>"'`:/]+:[^\s<>"'`@]+@/g],
  ['credential-assignment', /(?:api[_-]?key|access[_-]?token|refresh[_-]?token|client[_-]?secret)\s*["']?\s*[:=]\s*["'][A-Za-z0-9_.+\/-]{24,}["']/gi],
]
if (!historical) {
  // Match the prefix so a home directory alone or a name with spaces is enough.
  // Unix roots are case sensitive. A provider's /users API is not a home.
  rules.push(['local-workspace-path', /[a-z]:(?:\\+|\/(?!\/))Users[\\/]+/gi])
  rules.push(['local-workspace-path', /(?:file:\/\/|(?<![\w./:+-]))\/(?:Users|home|mnt\/[a-zA-Z]\/Users)\//g])
}
const findings = []
let reviewedFixtures = 0
let bytes = 0
// A fresh archive has no Git metadata. Walk its contents before installing
// dependencies. Never follow a link out of the extracted directory.
function archiveEntries(dir = root, prefix = '') {
  const entries = []
  for (const item of readdirSync(dir, { withFileTypes: true })) {
    const file = prefix + item.name
    if (/^(?:\.git|node_modules|\.ssh|\.env|\.codex|\.claude)$/i.test(item.name) ||
        /^(?:AGENTS|CLAUDE)\.md$/i.test(item.name) ||
        /^(?:build|data|tools\/deployment_acceptance)$/i.test(file) ||
        (!item.isFile() && !item.isDirectory())) {
      findings.push({ file, rule: 'unexpected-archive-entry' })
    } else if (item.isDirectory()) {
      entries.push(...archiveEntries(join(dir, item.name), file + '/'))
    } else {
      entries.push({ file })
    }
  }
  return entries
}
let entries
if (sourceTree) {
  entries = archiveEntries()
} else if (historical) {
  entries = git(['rev-list', '--objects', '--all']).toString().trim().split('\n').filter(Boolean)
    .map(line => {
      const split = line.indexOf(' ')
      return split < 0 ? null : { oid: line.slice(0, split), file: line.slice(split + 1) }
    }).filter(Boolean).filter(entry => git(['cat-file', '-t', entry.oid]).toString().trim() === 'blob')
} else {
  entries = git(['ls-files', '--stage', '-z']).toString().split('\0').filter(Boolean).map(entry => {
    const match = /^(\d+) ([0-9a-f]+) (\d)\t([\s\S]+)$/.exec(entry)
    if (!match || match[3] !== '0') throw new Error('Unmerged or malformed index')
    if (match[1] !== '100644' && match[1] !== '100755') throw new Error('Unexpected non-file index entry')
    return { oid: match[2], file: match[4] }
  })
}
if (entries.length === 0) throw new Error('Refusing to scan an empty source tree or Git index/history')
for (const { oid, file } of entries) {
  if (/(?:^|\/)admin-credentials\.json[^/]*$/i.test(file))
    findings.push({ file, rule: 'local-admin-credentials' })
  if (!historical && /(?:^|\/)(?:\.env(?:\..*)?|id_rsa.*|id_ed25519.*|known_hosts|authorized_keys|\.npmrc|\.netrc)$|\.(?:env|(?:db|sqlite3?)(?:-(?:wal|shm|journal)|\.before-restore-.*)?|log|pem|key|p12|pfx|backup|bak|tar|tar\.gz|tgz|zip)$/i.test(file) && !file.endsWith('.example'))
    findings.push({ file, rule: 'runtime-or-secret-file' })
  const blob = sourceTree ? readFileSync(join(root, file)) : git(['cat-file', 'blob', oid])
  bytes += blob.length
  const source = blob.toString('utf8')
  const lines = source.split('\n')
  for (const [rule, pattern] of rules) {
    pattern.lastIndex = 0
    for (const match of source.matchAll(pattern)) {
      const line = source.slice(0, match.index).split('\n').length
      const digest = createHash('sha256').update(lines[line - 1].replace(/\r$/, '')).digest('hex').toUpperCase()
      if (fixtures.has(file + ':' + digest)) reviewedFixtures++
      else findings.push({ file, line, rule, ...(historical ? { blob: oid } : {}) })
    }
  }
}
console.log(JSON.stringify({ scope: sourceTree ? 'source-archive' : historical ? 'reachable-history' : 'staged-index', files: entries.length, bytes, reviewedFixtures, findings }, null, 2))
if (findings.length) process.exitCode = 1

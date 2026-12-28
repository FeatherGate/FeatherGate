// Builds the console from frontend/src into web/dist, which the gateway embeds. --check compares
// without writing, and --export writes a customized copy of the Go source and the console elsewhere.
import { readFileSync, existsSync, mkdirSync, readdirSync, lstatSync, writeFileSync, rmSync, copyFileSync, mkdtempSync, renameSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { dirname, join, resolve, relative, isAbsolute, sep } from 'node:path'
import { parseArgs } from 'node:util'
import { build } from 'vite'
import { siteIcons } from './brand-assets.mjs'

const ui = dirname(fileURLToPath(import.meta.url))
const root = dirname(ui)
const release = JSON.parse(readFileSync(join(root, 'release.json'), 'utf8'))
function validatedHost(host) {
  if (!host || host.length > 253 || host.split('.').some(s => !/^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/i.test(s)))
    throw Error('Expected a DNS host without a scheme, path or port')
  return host
}

export async function renderConsole({api = 'api.example.invalid', machine = 'server'} = {}) {
  validatedHost(api)
  if (!/^[a-zA-Z0-9-]{1,63}$/.test(machine)) throw Error('Invalid machine label')
  const { output } = await build({
    root: ui, configFile: join(ui, 'vite.config.ts'), envFile: false,
    logLevel: 'error', build: { write: false },
    define: {
      __GATEWAY_API_URL__: JSON.stringify('https://' + api + '/v1'),
      __GATEWAY_MACHINE__: JSON.stringify(machine),
    }
  })
  const files = new Map(output.map(file => [file.fileName, file.type === 'chunk' ? file.code : Buffer.from(file.source).toString('utf8')]))
  const count = pattern => [...files.keys()].filter(name => pattern.test(name)).length
  if (files.size !== 3 || !files.has('index.html') || count(/^assets\/index-[\w-]+\.js$/) !== 1 || count(/^assets\/index-[\w-]+\.css$/) !== 1) throw Error('Unexpected Vite output')
  return files
}

function filesIn(dir, prefix = '') {
  if (!existsSync(dir)) return []
  if (!lstatSync(dir).isDirectory()) throw Error('Expected a directory: ' + prefix)
  return readdirSync(dir, {withFileTypes: true}).flatMap(entry => {
    const name = prefix + entry.name
    if (entry.isDirectory()) return filesIn(join(dir, entry.name), name + '/')
    if (!entry.isFile()) throw Error('Unexpected link or device: ' + name)
    return [name]
  })
}

// A linked directory inside the checkout would send a build somewhere else.
function refuseLinks(dest) {
  const rel = relative(root, dest)
  if (isAbsolute(rel) || rel.startsWith('..')) return
  let path = root
  for (const part of rel.split(sep)) {
    path = join(path, part)
    if (lstatSync(path, {throwIfNoEntry: false})?.isSymbolicLink()) throw Error('Refusing to build through a link: ' + relative(root, path))
  }
}

export function emitConsole(dest, files, check = false) {
  refuseLinks(dest)
  const previous = filesIn(dest)
  if (previous.some(name => !files.has(name) && !/^assets\/index-[\w-]+\.(css|js)$/.test(name)))
    throw Error('Unexpected files in embedded console directory')
  if (check) {
    if (previous.length !== files.size || [...files].some(([name, data]) =>
      !previous.includes(name) || readFileSync(join(dest, name), 'utf8') !== data))
      throw Error('Embedded assets differ from the build')
    return
  }
  // Swap in a complete new directory. Old files are never written to, because one may be a hard link
  // to another build, and a build that fails, say because a file is locked, puts them all back.
  mkdirSync(dirname(dest), {recursive: true})
  const stage = mkdtempSync(dest + '.')
  const [fresh, old] = [join(stage, 'new'), join(stage, 'old')]
  let onlyCopy = false // whether `old` holds a build that is nowhere else
  try {
    for (const [name, data] of files) {
      mkdirSync(dirname(join(fresh, name)), {recursive: true})
      writeFileSync(join(fresh, name), data, {flag: 'wx'})
    }
    if (existsSync(dest)) {
      renameSync(dest, old)
      onlyCopy = true
      if (String(filesIn(old)) !== String(previous)) throw Error('The console directory changed during the build')
    }
    renameSync(fresh, dest)
    onlyCopy = false
  } catch (error) {
    if (onlyCopy) {
      try { renameSync(old, dest) } catch { throw Error('The previous build could not be put back and is kept in ' + old, {cause: error}) }
      onlyCopy = false
    }
    throw error
  } finally {
    if (!onlyCopy) rmSync(stage, {recursive: true, force: true})
  }
}

// A customized build goes into a fresh directory, never into the Git index.
function exportGoSource(out, {api, admin}) {
  for (const dir of ['cmd', 'internal', 'web']) {
    for (const name of filesIn(join(root, dir))) {
      if (!name.endsWith('.go')) continue
      const target = join(out, dir, name)
      mkdirSync(dirname(target), {recursive: true})
      const text = readFileSync(join(root, dir, name), 'utf8')
        .replaceAll('api.example.invalid', api)
        .replaceAll('admin.example.invalid', admin)
      writeFileSync(target, text, {flag: 'wx'})
    }
  }
  // Go embeds these site icons separately from the three-file console.
  mkdirSync(join(out, 'assets/brand'), {recursive: true})
  for (const name of ['embed.go', ...siteIcons.keys()]) {
    const source = join(root, 'assets/brand', name)
    refuseLinks(source)
    copyFileSync(source, join(out, 'assets/brand', name))
  }
  for (const name of ['go.mod', 'go.sum', 'release.json', 'LICENSE', 'THIRD_PARTY_NOTICES.md']) {
    const source = join(root, name)
    refuseLinks(source)
    copyFileSync(source, join(out, name))
  }
}

export async function main() {
  const {values} = parseArgs({options: {check: {type:'boolean'}, export: {type:'string'}}})
  if (values.export !== undefined) {
    if (values.check || !values.export) throw Error('Provide a new output directory')
    const out = resolve(values.export)
    const rel = relative(root, out)
    if (existsSync(out) || (!isAbsolute(rel) && !rel.startsWith('..' + (process.platform === 'win32' ? '\\' : '/'))))
      throw Error('Use a new directory outside the checkout')
    const settings = {
      api: validatedHost(process.env.GATEWAY_PRESET_HOST || 'api.example.invalid'),
      admin: validatedHost(process.env.GATEWAY_BUILD_ADMIN_HOST || 'admin.example.invalid'),
      machine: process.env.GATEWAY_BUILD_LABEL || 'server'
    }
    if (settings.api.toLowerCase() === settings.admin.toLowerCase()) throw Error('Use separate hosts')
    const files = await renderConsole(settings)
    mkdirSync(out, {mode: 0o700})
    exportGoSource(out, settings)
    emitConsole(join(out, 'web/dist'), files)
  } else {
    emitConsole(join(root, 'web/dist'), await renderConsole(), !!values.check)
  }
  console.log(release.version + ' console ' + (values.check ? 'verified' : 'built'))
}

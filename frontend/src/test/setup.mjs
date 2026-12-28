import { readFile } from 'node:fs/promises'
import { stripTypeScriptTypes } from 'node:module'
import vm from 'node:vm'
import * as vue from 'vue'
import { compileScript, parse } from 'vue/compiler-sfc'

const src = new URL('../', import.meta.url)
const runtime = { ...vue, onMounted() {}, onActivated() {}, onDeactivated() {}, onBeforeUnmount() {}, withDirectives: node => node }

// Share the HTTP error identity with fixtures that simulate a gateway refusal.
export class MockApiError extends Error {
  constructor(message, status, code) {
    super(message)
    this.status = status
    this.code = code
  }
}

// Run the actual setup and its local TS dependencies in a fresh module graph per case.
// The browser suite covers child components, DOM lifecycle and real HTTP boundaries.
export async function setup(file, api, emit, props = {}, inlineTemplate = !!emit, confirm = () => true) {
  const component = await compilePage(file, api, inlineTemplate, confirm)
  return component.setup(props, { expose() {}, emit })
}

export async function compilePage(file, api, inlineTemplate = true, confirm = () => true) {
  const context = vm.createContext({ window: { location: { hash: '' }, confirm, setTimeout() {}, clearTimeout() {} }, Error, TypeError, RangeError, URL, URLSearchParams, AbortController, TextEncoder, TextDecoder, console })
  const http = {
    ApiError: MockApiError, api, jsonBody: JSON.stringify, setCsrfToken() {},
    resetSession() {}, configureAuth() {}, refreshSession() {}, downloadExport() {},
  }
  const stub = exports => new vm.SyntheticModule(Object.keys(exports), function () {
    for (const [name, value] of Object.entries(exports)) this.setExport(name, value)
  }, { context })
  const compile = (content, identifier) => new vm.SourceTextModule(
    stripTypeScriptTypes(content, { mode: 'transform', disableExperimentalWarning: true }),
    { context, identifier },
  )
  const modules = new Map([['vue', stub(runtime)], [new URL('api.ts', src).href, stub(http)]])
  async function dependency(url) {
    if (url.endsWith('.vue')) return stub({ default: { file: './' + url.slice(src.href.length), render: () => null } })
    return compile(await readFile(new URL(url), 'utf8'), url)
  }
  const url = new URL(file, src)
  const { descriptor } = parse(await readFile(url, 'utf8'), { filename: file })
  const script = compileScript(descriptor, { id: 'page-test', inlineTemplate })
  const page = compile(script.content, url.href)
  await page.link((specifier, parent) => {
    if (specifier === 'vue') return modules.get(specifier)
    // Vue compiles static image URLs as imports. The browser suite checks Vite's inline data.
    if (specifier.endsWith('.svg?inline')) return stub({ default: specifier })
    const file = /\.(ts|vue)$/.test(specifier) ? specifier : specifier + '.ts'
    const id = new URL(file, parent.identifier).href
    if (!modules.has(id)) modules.set(id, dependency(id))
    return modules.get(id)
  })
  await page.evaluate()
  return page.namespace.default
}

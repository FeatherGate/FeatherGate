// Runs the built console in Chromium against a loopback mock of the admin API.
// CONSOLE_DIST selects another build than the embedded web/dist, such as an exported one.
import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import { createServer } from 'node:http'
import { extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { chromium } from 'playwright-core'
import { serveBrand } from '../brand-assets.mjs'

const dist = resolve(process.env.CONSOLE_DIST ?? fileURLToPath(new URL('../../web/dist', import.meta.url)))
const types = { '.html': 'text/html; charset=utf-8', '.js': 'text/javascript; charset=utf-8', '.css': 'text/css; charset=utf-8' }
// Same policy as internal/app/server.go serveSPA.
const csp = "default-src 'self'; connect-src 'self'; img-src 'self' data: blob:; media-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'"

const SESSION = 'synthetic-session'
const CSRF = 'synthetic-csrf'
export const sessionCookies = [`gw_admin_session=${SESSION}; Path=/; HttpOnly; SameSite=Strict`, `gw_admin_csrf=${CSRF}; Path=/; SameSite=Strict`]
export const clearedCookies = sessionCookies.map(cookie => cookie.replace(/=[^;]*/, '=') + '; Max-Age=0')

// Why requireAdminSession in internal/app/server.go would reject a request, if it would.
function refusal({ method, headers }) {
  const cookies = Object.fromEntries((headers.cookie ?? '').split('; ').map(cookie => cookie.split('=')))
  if (cookies.gw_admin_session !== SESSION) return 'without the session cookie'
  if (method === 'GET') return null
  if (headers.origin !== `http://${headers.host}`) return 'from another origin'
  if (cookies.gw_admin_csrf !== CSRF) return 'without the CSRF cookie'
  return headers['x-csrf-token'] === CSRF ? null : 'without the CSRF token'
}

const baseRoutes = {
  'GET /auth/session': () => ({ body: { username: 'tester', must_change_password: false } }),
  'GET /system/status': () => ({ body: {} }),
}

// Requests that sentBy matched to an action, per case.
const expected = new WeakSet()

// A handler returns { status, body, headers } for JSON, { status: 204 } for no content, or
// { stream } to write the response itself.
async function startServer(routes) {
  const requests = []
  const unexpected = []
  const server = createServer(async (req, res) => {
    const url = new URL(req.url, 'http://127.0.0.1')
    try {
      if (url.pathname.startsWith('/admin/api/')) {
        const path = url.pathname.slice('/admin/api'.length)
        const handler = routes[`${req.method} ${path}`]
        const chunks = []
        for await (const chunk of req) chunks.push(chunk)
        const text = Buffer.concat(chunks).toString('utf8')
        // The gateway reads the first of repeated parameters, so a repeat is always a mistake.
        const names = [...url.searchParams.keys()]
        if (new Set(names).size !== names.length) unexpected.push(`repeated query parameter: ${req.url}`)
        const request = { method: req.method, path, query: Object.fromEntries(url.searchParams), headers: req.headers, body: text ? JSON.parse(text) : undefined }
        requests.push(request)
        const refused = path === '/auth/login' ? null : refusal(req)
        if (!handler) unexpected.push(`${req.method} ${path}`)
        const { status = 200, body, headers, stream } = handler ? await handler(request) : { status: 404, body: { error: 'not mocked' } }
        // Asking for the session without having one is how the login page is reached.
        if (refused && !(path === '/auth/session' && status === 401)) unexpected.push(`${req.method} ${path} ${refused}`)
        if (stream) return await stream(res)
        res.writeHead(status, { ...(body === undefined ? {} : { 'Content-Type': 'application/json; charset=utf-8' }), ...headers })
        res.end(JSON.stringify(body))
        return
      }
      if (serveBrand(url.pathname, res)) return
      const asset = /^\/assets\/[\w.-]+$/.test(url.pathname) ? url.pathname.slice(1) : 'index.html'
      const data = await readFile(join(dist, asset))
      res.writeHead(200, { 'Content-Type': types[extname(asset)] ?? 'application/octet-stream', ...(asset === 'index.html' ? { 'Content-Security-Policy': csp } : {}) })
      res.end(data)
    } catch (error) {
      unexpected.push(`${req.method} ${url.pathname}: ${error.message}`)
      if (!res.headersSent) res.writeHead(500)
      res.end()
    }
  })
  await new Promise(done => server.listen(0, '127.0.0.1', done))
  return {
    origin: `http://127.0.0.1:${server.address().port}`, requests, unexpected,
    close: () => new Promise(done => { server.close(done); server.closeAllConnections() }),
  }
}

// Retry an assertion until it holds; the last failure is reported on timeout.
export async function until(check, timeout = 5000) {
  const deadline = Date.now() + timeout
  for (;;) {
    try { return await check() } catch (error) {
      if (Date.now() > deadline) throw error
      await new Promise(done => setTimeout(done, 25))
    }
  }
}

export const launch = () => chromium.launch()

// Opens the console at `hash` with a fixed clock, runs `body`, then fails on page errors,
// unmocked API calls, requests the gateway would refuse, writes no sentBy expected and any request leaving the loopback server.
// `timers: 'manual'` also stops the page's timers until the case advances them with
// page.clock.runFor. `signedIn: false` starts without the gateway's cookies.
export async function withConsole(browser, {
  hash, routes, now, timezoneId = 'Asia/Shanghai',
  viewport = { width: 1440, height: 1000 }, timers = 'running', signedIn = true,
}, body) {
  const server = await startServer({ ...baseRoutes, ...routes })
  try {
    const context = await browser.newContext({
      timezoneId, viewport, locale: 'zh-CN', acceptDownloads: true,
      // Phones lay the page out by its viewport meta tag; desktop browsers ignore the tag.
      isMobile: viewport.width < 600, hasTouch: viewport.width < 600,
    })
    try {
      const errors = []
      if (signedIn) await context.addCookies([
        { name: 'gw_admin_session', value: SESSION, url: server.origin, httpOnly: true, sameSite: 'Strict' },
        { name: 'gw_admin_csrf', value: CSRF, url: server.origin, sameSite: 'Strict' },
      ])
      await context.route(url => url.origin !== server.origin && url.protocol.startsWith('http'), route => {
        errors.push(`external request: ${route.request().url()}`)
        return route.abort()
      })
      const page = await context.newPage()
      page.setDefaultTimeout(8000)
      const loading = new Set()
      page.on('request', request => loading.add(request))
      for (const event of ['requestfinished', 'requestfailed']) page.on(event, request => loading.delete(request))
      page.on('pageerror', error => errors.push(`page error: ${error.message}`))
      // ErrorBoundary reports a failed page render here instead of throwing.
      page.on('console', message => { if (message.text().includes('[page-render-error]')) errors.push(message.text()) })
      if (timers === 'manual') {
        // The clock runs until it is paused, and pausing cannot move it back.
        await page.clock.install({ time: new Date(now).getTime() - 60_000 })
        await page.clock.pauseAt(now)
      } else await page.clock.setFixedTime(now)
      await page.goto(`${server.origin}/${hash}`)
      // Waits until no request is running and the page has reacted to the last responses.
      const settled = async () => {
        for (let quiet = 0; quiet < 3; quiet += 1) {
          if (loading.size) quiet = 0
          await until(() => assert.deepEqual([...loading].map(request => request.url()), []))
          await page.evaluate(() => 0)
          await new Promise(done => setTimeout(done, 10))
        }
      }
      await body({ page, requests: server.requests, context, settled })
      await settled() // so a repeated write is not missed
      const surplus = server.requests.filter(request => request.method !== 'GET' && !expected.has(request)).map(request => `unexpected write: ${request.method} ${request.path}`)
      assert.deepEqual([...errors, ...server.unexpected, ...surplus], [])
    } finally {
      await context.close()
    }
  } finally {
    await server.close()
  }
}

// Both wrapped and explicit labels are supported. Keep prefix matching for units
// and optional text, but never treat a help button as an editable control.
export function labelled(scope, name) {
  const pattern = new RegExp(`^\\s*${name.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}`)
  const wrapped = scope.locator('label').filter({ hasText: pattern }).locator('input, select, textarea')
  return wrapped.or(scope.locator('.form-field > :is(input, select, textarea)').and(scope.getByLabel(pattern)))
}

// Runs an action that must send exactly one matching request, and returns that request. A repeated
// write that follows later fails the case in withConsole.
export async function sentBy(requests, match, action) {
  const matching = () => requests.filter(request => `${request.method} ${request.path}` === match)
  const count = matching().length
  await action()
  await until(() => assert.ok(matching().length > count, `no ${match} was sent`))
  const [request, ...repeated] = matching().slice(count)
  assert.equal(repeated.length, 0, `${match} was sent more than once`)
  expected.add(request)
  return request
}

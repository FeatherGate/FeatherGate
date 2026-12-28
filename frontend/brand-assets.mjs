import { readFileSync } from 'node:fs'

export const siteIcons = new Map([
  ['favicon.ico', 'image/x-icon'],
  ['favicon.svg', 'image/svg+xml'],
  ['apple-touch-icon.png', 'image/png'],
])

// Only expose the browser icons. In development Vue also resolves template
// URLs against the Vite root instead of inlining them as it does in production.
export function serveBrand(path, response, dev = false) {
  const name = path.slice(1)
  const type = siteIcons.get(name)
  if (type) {
    response.setHeader('Content-Type', type)
    response.end(readFileSync(new URL('../assets/brand/' + name, import.meta.url)))
  } else if (dev && /^\/assets\/brand\/(mark|feathergate|feathergate-dark)\.svg$/.test(path)) {
    response.setHeader('Content-Type', 'image/svg+xml')
    response.end(readFileSync(new URL('..' + path, import.meta.url)))
  } else return false
  return true
}

import type { JsonObject, SessionResponse } from './types'

import { localizedError } from './i18n/core.ts'
import { calendarDate } from './i18n/time.ts'
import { errorsText as t } from './i18n/messages/errors.ts'

export const API_PREFIX = '/admin/api'

let sessionGeneration = 0
let csrfToken = ''
let onUnauthorized: (() => void) | undefined

function cookieValue(name: string): string {
  const prefix = `${encodeURIComponent(name)}=`
  for (const part of document.cookie.split(';')) {
    const value = part.trim()
    if (value.startsWith(prefix)) return decodeURIComponent(value.slice(prefix.length))
  }
  return ''
}

export class ApiError extends Error {
  constructor(
    message: string | (() => string),
    public readonly status: number,
    public readonly code?: string,
    public readonly details?: unknown,
  ) {
    super(typeof message === 'string' ? message : '')
    if (typeof message === 'function') localizedError(message, this)
  }
}

export function configureAuth(handler: () => void) {
  onUnauthorized = handler
}

export function setCsrfToken(token?: string) {
  csrfToken = token ?? ''
}

export function resetSession(token?: string) {
  sessionGeneration += 1
  setCsrfToken(token)
}

async function fetchAdmin(path: string, init: RequestInit) {
  const generation = sessionGeneration
  const response = await fetch(`${API_PREFIX}${path}`, {
    ...init,
    credentials: 'same-origin',
    cache: 'no-store',
  })
  // The response belongs to the login that sent the request, even for the same username.
  if (generation === sessionGeneration) {
    if (response.status === 401) onUnauthorized?.()
    else {
      const token = response.headers.get('X-CSRF-Token') || cookieValue('gw_admin_csrf')
      if (token) setCsrfToken(token)
    }
  }
  return response
}

function isMutation(method: string) {
  return !['GET', 'HEAD', 'OPTIONS'].includes(method.toUpperCase())
}

// `readStream` accepts an event stream instead of JSON for a successful response.
export async function api<T>(path: string, init: RequestInit = {}, readStream?: (response: Response) => Promise<T>): Promise<T> {
  const method = init.method ?? 'GET'
  const headers = new Headers(init.headers)
  headers.set('Accept', readStream ? 'text/event-stream' : 'application/json')
  if (init.body !== undefined && !(init.body instanceof FormData)) {
    headers.set('Content-Type', 'application/json')
  }
  if (isMutation(method)) {
    const csrf = csrfToken || cookieValue('gw_admin_csrf')
    if (csrf) headers.set('X-CSRF-Token', csrf)
  }

  const response = await fetchAdmin(path, { ...init, method, headers })
  const contentType = response.headers.get('content-type') ?? ''
  if (readStream && response.ok && contentType.split(';')[0].trim().toLowerCase() === 'text/event-stream') return readStream(response)
  const payload = contentType.includes('application/json')
    ? await response.json().catch(() => {
        if (response.ok) throw new ApiError(t('invalidResponse'), response.status, 'invalid_response')
        return null
      })
    : await response.text().catch(() => '')

  if (!response.ok) {
    const object = payload && typeof payload === 'object' ? (payload as JsonObject) : undefined
    const errorObject = object?.error && typeof object.error === 'object' ? (object.error as JsonObject) : object
    const text = [object?.error, errorObject?.message, payload].find((item) => typeof item === 'string' && item.trim())
    const status = response.status
    const message = text ? String(text) : () => t('request', { status })
    throw new ApiError(
      message,
      response.status,
      typeof errorObject?.code === 'string' ? errorObject.code : undefined,
      errorObject?.details ?? object,
    )
  }

  return payload as T
}

export function jsonBody(value: unknown): string {
  return JSON.stringify(value)
}

export async function refreshSession(): Promise<SessionResponse> {
  const payload = await api<SessionResponse | { username: string; must_change_password: boolean }>('/auth/session')
  return 'authenticated' in payload
    ? payload
    : { authenticated: true, user: { username: payload.username, must_change_password: payload.must_change_password } }
}

export async function downloadExport(): Promise<void> {
  const response = await fetchAdmin('/config/export', { headers: { Accept: 'application/json' } })
  if (!response.ok) throw new ApiError(() => t('exportFailed'), response.status, 'export_failed')
  const blob = await response.blob()
  const url = URL.createObjectURL(blob)
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = `feathergate-config-${calendarDate(Date.now())}.json`
  anchor.click()
  URL.revokeObjectURL(url)
}

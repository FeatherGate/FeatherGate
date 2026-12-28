import { localizedError } from '../../i18n/core.ts'
import { playgroundText as t } from '../../i18n/messages/playground.ts'

// The gateway holds the browser connection open with comments and ends it with one `result` event,
// whatever the upstream did. See internal/app/playground_sse.go.
const maxResultBytes = 128 * 1024 * 1024

const aborted = (signal: AbortSignal) => (signal.reason instanceof Error && signal.reason.name === 'AbortError' ? signal.reason : new DOMException(t('cancelled'), 'AbortError'))

export async function readPlaygroundResult(response: Response, signal?: AbortSignal | null, limit = maxResultBytes): Promise<Record<string, unknown>> {
  if (!response.body) throw localizedError(() => t('noStream'))
  const reader = response.body.getReader()
  const cancel = () => { void reader.cancel().catch(() => {}) }
  signal?.addEventListener('abort', cancel, { once: true })
  const decoder = new TextDecoder('utf-8', { fatal: true })
  const encoder = new TextEncoder()
  let line: string[] = [] // parts of an unfinished line
  let event = ''
  let data: string[] = []
  let size = 0 // UTF-8 bytes of the unfinished event, counting one per line ending
  let afterCR = false

  // Returns the result once the event is complete.
  function endLine(): Record<string, unknown> | undefined {
    const text = line.join('')
    line = []
    if (text) {
      const [, field, value] = /^([^:]*)(?:: ?([^]*))?$/.exec(text) ?? []
      if (field === 'event') event = value ?? ''
      else if (field === 'data') data.push(value ?? '')
      return undefined
    }
    size = 0
    if (!event && !data.length) return undefined
    if (event !== 'result') throw localizedError(() => t('unexpectedEvent'))
    let result: unknown
    try { result = JSON.parse(data.join('\n')) } catch { throw localizedError(() => t('invalidResultJSON')) }
    if (!result || typeof result !== 'object' || Array.isArray(result)) throw localizedError(() => t('invalidResult'))
    return result as Record<string, unknown>
  }

  function consume(text: string): Record<string, unknown> | undefined {
    if (!text) return undefined
    if (afterCR && text.startsWith('\n')) {
      afterCR = false
      return consume(text.slice(1))
    }
    afterCR = text.endsWith('\r')
    const parts = text.split(/\r\n|\r|\n/)
    for (const [index, part] of parts.entries()) {
      const ended = index < parts.length - 1
      size += encoder.encode(part).byteLength + (ended ? 1 : 0)
      if (size > limit) throw localizedError(() => t('resultTooLarge'))
      if (part) line.push(part)
      const result = ended ? endLine() : undefined
      if (result) return result
    }
    return undefined
  }

  try {
    for (;;) {
      if (signal?.aborted) throw aborted(signal)
      const { value, done } = await reader.read()
      if (signal?.aborted) throw aborted(signal)
      let text: string
      try { text = decoder.decode(value, { stream: !done }) } catch { throw localizedError(() => t('invalidEncoding')) }
      const result = consume(text)
      if (result) return result
      if (done) throw localizedError(() => t('earlyClose'))
    }
  } catch (error) {
    // Cancelling the reader looks like the end of the stream.
    if (signal?.aborted) throw aborted(signal)
    throw error
  } finally {
    signal?.removeEventListener('abort', cancel)
    cancel()
    reader.releaseLock()
  }
}

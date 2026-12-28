// Synthetic POST /admin/api/tools/playground responses. Fields follow internal/app/playground.go.
import { attempt } from './admin.fixture.mjs'

export function result(values = {}) {
  return {
    api: 'chat', request_id: 'req-play', success: true, http_status: 200, attempts: [attempt()], diagnostics: { version: 1, request_outcome: 'success' }, duration_ms: 1500,
    text: 'synthetic answer', usage: { input_tokens: 12, output_tokens: 3, quality: 'real' }, credentials_persisted: false, upstream_requests: [], cost_nano: null, actual_route: 'route-alpha', ...values,
  }
}

// The gateway opens with a keep-alive comment and ends with one `result` event.
export const sse = (...chunks) => ({ stream: async res => {
  res.writeHead(200, { 'Content-Type': 'text/event-stream' })
  for (const chunk of chunks) {
    res.write(chunk)
    await new Promise(done => setTimeout(done, 10))
  }
  res.end()
} })
export const finished = values => sse(': keep-alive\n\n', `event: result\ndata: ${JSON.stringify(result(values))}\n\n`)

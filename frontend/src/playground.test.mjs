import assert from 'node:assert/strict'
import test from 'node:test'
import {
  applyPlaygroundOutput,
  createPlaygroundImageStore,
  imageOutputGroups,
  maxPlaygroundImageBytes,
  parsePlaygroundMedia,
  sanitizePlaygroundDebug,
  supportsImageOutput,
} from './playground.ts'

const pngURL = 'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+aGKsAAAAASUVORK5CYII='
const png = { url: pngURL, mime_type: 'image/png', bytes: 68 }
const imageRoute = { enabled: true, available: true, provider_protocol: 'openai', capabilities: { output_image: 'supported', output_text: 'unsupported', chat: 'unknown' } }

// Run with Node 24+: node --test src/*.test.mjs
test('image output only selects confirmed, enabled OpenAI routes without requiring output_text', () => {
  assert.equal(supportsImageOutput(imageRoute), true)
  assert.equal(supportsImageOutput(undefined), false)
  for (const override of [
    { enabled: false }, { available: false }, { provider_protocol: 'gemini' },
    { provider_protocol: 'anthropic' }, { provider_protocol: undefined },
    { capabilities: { output_image: 'unknown' } }, { capabilities: { output_image: 'unsupported' } },
  ]) assert.equal(supportsImageOutput({ ...imageRoute, ...override }), false)
  const groups = [
    { id: 1, enabled: true, routes: [imageRoute] },
    { id: 2, enabled: false, routes: [imageRoute] },
    { id: 3, enabled: true, routes: [{ ...imageRoute, provider_protocol: 'gemini' }] },
    { id: 4, enabled: true, routes: [] },
  ]
  assert.deepEqual(imageOutputGroups(groups).map((group) => group.id), [1])
})

test('image requests use explicit modalities and stay non-streaming without forcing size defaults', () => {
  const original = { model: 'image-model', messages: [{ role: 'user', content: 'a flower' }], stream: true, modalities: ['audio'] }
  const request = applyPlaygroundOutput(original, 'image')
  assert.deepEqual(request.modalities, ['image'])
  assert.equal(request.stream, false)
  assert.equal('image_config' in request, false)
  assert.equal(request.model, original.model)
  assert.deepEqual(request.messages, original.messages)
  assert.equal(original.stream, true)
  assert.deepEqual(original.modalities, ['audio'])
})

test('optional aspect ratio and image size map to image_config and visible controls take precedence', () => {
  const request = applyPlaygroundOutput({ stream: true, image_config: { aspect_ratio: '1:1', extra: 'keep' } }, 'image', { aspectRatio: '16:9', imageSize: '2K' })
  assert.deepEqual(request.image_config, { aspect_ratio: '16:9', image_size: '2K', extra: 'keep' })
  assert.deepEqual(applyPlaygroundOutput({}, 'image', { aspectRatio: '1:1' }).image_config, { aspect_ratio: '1:1' })
  assert.deepEqual(applyPlaygroundOutput({}, 'image', { imageSize: '4K' }).image_config, { image_size: '4K' })
  assert.throws(() => applyPlaygroundOutput({}, 'image', { aspectRatio: 'file:///bad' }), /比例/)
  assert.throws(() => applyPlaygroundOutput({}, 'image', { imageSize: 'huge' }), /尺寸/)
})

test('text mode preserves its streaming behavior and does not accidentally request images via advanced JSON', () => {
  const request = applyPlaygroundOutput({ stream: true, temperature: 0.7, modalities: ['image'], image_config: { image_size: '4K' } }, 'text')
  assert.deepEqual(request, { stream: true, temperature: 0.7 })
})

test('non-streaming admin results preserve accompanying text and decode valid image data into memory', async () => {
  const parsed = parsePlaygroundMedia({ success: true, text: 'Here is your picture.', images: [png], response: { choices: [] } })
  assert.equal(parsed.text, 'Here is your picture.')
  assert.equal(parsed.images.length, 1)
  assert.equal(parsed.images[0].mime_type, 'image/png')
  assert.equal(parsed.images[0].bytes, 68)
  assert.equal(parsed.images[0].blob.type, 'image/png')
  assert.equal(parsed.images[0].blob.size, 68)
  assert.equal(parsed.rejectedImages, 0)
  assert.equal(new Uint8Array(await parsed.images[0].blob.arrayBuffer())[0], 0x89)
})

test('image MIME, format signature, scheme and base64 are checked before rendering or download', () => {
  const unsafe = [
    { url: 'https://example.com/picture.png', mime_type: 'image/png' },
    { url: 'javascript:alert(1)', mime_type: 'image/png' },
    { url: 'data:image/svg+xml;base64,PHN2Zz48L3N2Zz4=', mime_type: 'image/svg+xml' },
    { url: 'data:text/html;base64,PGh0bWw+PC9odG1sPg==', mime_type: 'text/html' },
    { url: 'data:image/png;base64,PGh0bWw+PC9odG1sPg==', mime_type: 'image/png' },
    { url: 'data:image/png;base64,not?base64', mime_type: 'image/png' },
    { ...png, mime_type: 'image/jpeg' },
    { url: 'data:image/png;base64,AAAAA', mime_type: 'image/png' },
    { url: 'data:image/png;base64,', mime_type: 'image/png' },
    null, [], 'not-an-image', { url: 123 },
  ]
  const parsed = parsePlaygroundMedia({ images: unsafe })
  assert.equal(parsed.images.length, 0)
  assert.equal(parsed.rejectedImages, unsafe.length)
  // Byte metadata is not authoritative; the actual decoded size is used.
  assert.equal(parsePlaygroundMedia({ images: [{ ...png, bytes: -1 }] }).images[0].bytes, 68)
})

test('supported JPEG, GIF and WebP signatures retain their own MIME and fixed filename extensions', () => {
  const examples = [
    ['image/jpeg', [0xff, 0xd8, 0xff, 0xe0], 'jpg'],
    ['image/gif', [0x47, 0x49, 0x46, 0x38, 0x39, 0x61], 'gif'],
    ['image/webp', [0x52, 0x49, 0x46, 0x46, 0, 0, 0, 0, 0x57, 0x45, 0x42, 0x50], 'webp'],
  ]
  const parsed = parsePlaygroundMedia({ images: examples.map(([mime, data]) => ({ url: `data:${mime};base64,${Buffer.from(data).toString('base64')}`, mime_type: mime })) })
  assert.deepEqual(parsed.images.map((image) => image.mime_type), examples.map(([mime]) => mime))
  let index = 0
  const store = createPlaygroundImageStore({ createObjectURL: () => `blob:example/${++index}`, revokeObjectURL: () => {} })
  assert.deepEqual(store.replace(parsed.images).map((image) => image.filename), ['playground-image-1.jpg', 'playground-image-2.gif', 'playground-image-3.webp'])
  store.clear()
})

test('missing images, malformed payloads and empty text do not fabricate output', () => {
  for (const payload of [undefined, null, [], 'text', { text: null }, { text: { content: 'unexpected' } }]) {
    assert.deepEqual(parsePlaygroundMedia(payload), { text: '', images: [], rejectedImages: 0 })
  }
  assert.deepEqual(parsePlaygroundMedia({ text: 'text-only', images: null }), { text: 'text-only', images: [], rejectedImages: 0 })
  assert.equal(parsePlaygroundMedia({ images: {} }).rejectedImages, 1)
})

test('image limits match the backend: four images, 16 MiB per image, 24 MiB total', () => {
  assert.equal(parsePlaygroundMedia({ images: Array(5).fill(png) }).images.length, 4)
  assert.equal(parsePlaygroundMedia({ images: Array(5).fill(png) }).rejectedImages, 1)
  const paddedPNG = (bytes) => {
    const buffer = Buffer.alloc(bytes)
    Buffer.from(pngURL.split(',')[1], 'base64').copy(buffer)
    return { url: `data:image/png;base64,${buffer.toString('base64')}`, mime_type: 'image/png' }
  }
  const oversize = parsePlaygroundMedia({ images: [paddedPNG(maxPlaygroundImageBytes + 1)] })
  assert.equal(oversize.images.length, 0)
  assert.equal(oversize.rejectedImages, 1)
  const total = parsePlaygroundMedia({ images: [paddedPNG(13 * 1024 * 1024), paddedPNG(12 * 1024 * 1024)] })
  assert.equal(total.images.length, 1)
  assert.equal(total.rejectedImages, 1)
})

test('preview replacement, clear and partial construction failure revoke object URLs exactly once', () => {
  const parsed = parsePlaygroundMedia({ images: [png] }).images
  const revoked = []
  let next = 0
  const store = createPlaygroundImageStore({ createObjectURL: () => `blob:example/${++next}`, revokeObjectURL: (url) => revoked.push(url) })
  assert.equal(store.replace(parsed)[0].url, 'blob:example/1')
  assert.equal(store.replace(parsed)[0].url, 'blob:example/2')
  assert.deepEqual(revoked, ['blob:example/1'])
  store.clear()
  store.clear()
  assert.deepEqual(revoked, ['blob:example/1', 'blob:example/2'])

  const failureStore = createPlaygroundImageStore({ createObjectURL: () => { if (++next === 4) throw new Error('URL creation failed'); return `blob:example/${next}` }, revokeObjectURL: (url) => revoked.push(url) })
  assert.throws(() => failureStore.replace([parsed[0], parsed[0]]), /URL creation failed/)
  failureStore.clear()
  assert.deepEqual(revoked, ['blob:example/1', 'blob:example/2', 'blob:example/3'])
})

test('debug payloads keep diagnostic evidence but never print image binary or credentials', () => {
  const binary = pngURL.split(',')[1]
  const debug = {
    api_key: 'private-key',
    diagnostics: { error_code: 'upstream_invalid_image', version: 1 },
    response: { choices: [{ message: { images: [{ image_url: { url: pngURL } }] } }], data: [{ b64_json: binary }] },
    raw_sse: `data: {"images":[{"url":"${pngURL}"}]}\n\n`,
    images: [{ mime_type: 'image/png', bytes: 68 }],
  }
  const sanitized = sanitizePlaygroundDebug(debug)
  const serialized = JSON.stringify(sanitized)
  assert.equal(serialized.includes(binary), false)
  assert.equal(serialized.includes('private-key'), false)
  assert.deepEqual(sanitized.diagnostics, debug.diagnostics)
  assert.deepEqual(sanitized.images, debug.images)
  assert.equal(debug.api_key, 'private-key')
  assert.equal(JSON.stringify(sanitizePlaygroundDebug({ response: JSON.stringify({ data: [{ b64_json: 'A'.repeat(200) }] }) })).includes('A'.repeat(200)), false)
  assert.equal(JSON.stringify(sanitizePlaygroundDebug({ response: JSON.stringify({ data: [{ b64_json: binary }] }) })).includes(binary), false)
})

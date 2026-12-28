import assert from 'node:assert/strict'
import test from 'node:test'
import { dataURL, openAttachment } from './attachment.ts'
import { buildRequest, createPrompt } from './request.ts'
import { costParts, formatTestCost } from './result.ts'
import { readPlaygroundResult } from './stream.ts'

const build = (prompt, input = {}, output = 'text') => buildRequest(output, { ...createPrompt(), system: '', user: 'hi', ...prompt }, { model: 'm', image: '', audio: null, ...input })
const response = chunks => new Response(new ReadableStream({ start(controller) {
  for (const chunk of chunks) controller.enqueue(typeof chunk === 'string' ? new TextEncoder().encode(chunk) : chunk)
  controller.close()
} }))
const read = (...chunks) => readPlaygroundResult(response(chunks))

test('page controls win over the advanced JSON, and a cleared one removes nothing it does not own', () => {
  assert.deepEqual(build({ stream: false, advanced_json: '{"model":"x","stream":true,"seed":1,"temperature":2,"max_tokens":9,"stream_options":{"a":1}}' }),
    { model: 'm', stream: false, seed: 1, temperature: 2, stream_options: { a: 1 }, messages: [{ role: 'user', content: 'hi' }] })
  assert.deepEqual(build({ include_usage: false, advanced_json: '{"stream_options":{"include_usage":true}}' }).stream_options, undefined)
  assert.deepEqual(build({ include_usage: false, advanced_json: '{"stream_options":{"include_usage":true,"a":1}}' }).stream_options, { a: 1 })
  for (const written of ['x', [1]]) assert.deepEqual(build({ include_usage: false, advanced_json: JSON.stringify({ stream_options: written }) }).stream_options, written)
  assert.equal(build({ include_usage: false, advanced_json: '{"stream_options":null}' }).stream_options, null)
  assert.equal(build({ temperature: 0 }).temperature, 0)
})

test('Responses drops Chat Completions fields and keeps its own nested settings', () => {
  assert.deepEqual(build({ api: 'responses', summary: 'auto', advanced_json: '{"instructions":"x","previous_response_id":"y","max_output_tokens":1,"reasoning":{"effort":"low"},"text":[]}' }), {
    model: 'm', stream: true, store: false, reasoning: { effort: 'low', summary: 'auto' }, text: [], input: [{ role: 'user', content: [{ type: 'input_text', text: 'hi' }] }],
  })
})

test('input an API cannot use is refused with the reason', () => {
  const audio = { data: 'AA', format: 'flac', filename: 'a.flac', mime: 'audio/flac' }
  assert.throws(() => build({}, { audio }), /只支持 WAV 或 MP3，请重新选择/)
  assert.equal(build({ api: 'transcriptions', advanced_json: '{"stream":true}' }, { audio }).stream, undefined)
  assert.throws(() => build({ api: 'responses', user: ' ' }, { audio }), /请输入文字，或选择图像文件/)
  assert.throws(() => build({ api: 'decisions', questions_json: '[]' }), /非空数组/)
  assert.throws(() => build({ api: 'decisions', questions_json: ' ' }), /问题 JSON 不是合法 JSON/)
  assert.deepEqual(build({ api: 'decisions', user: '', questions_json: '[1]' }, { image: 'data:x' }).input, [{ role: 'user', content: [{ type: 'input_image', image_url: 'data:x' }] }])
})

test('attachments are limited by extension and by the size the API accepts', () => {
  const file = (name, size) => ({ name, size })
  const image = openAttachment('image', file('A.JPG', 1), 'chat')
  assert.equal(image.mime, 'image/jpeg')
  // An empty file is still sent, so the gateway can refuse it.
  assert.deepEqual([dataURL(null), dataURL(image), dataURL({ ...image, data: '' })], ['', '', 'data:image/jpeg;base64,'])
  assert.equal(openAttachment('audio', file('a.m4a', 13 << 20), 'transcriptions').mime, 'audio/mp4')
  assert.throws(() => openAttachment('audio', file('a.m4a', 1), 'chat'), /只支持 WAV 或 MP3 音频文件/)
  assert.throws(() => openAttachment('audio', file('a.wav', 13 << 20), 'chat'), /不能超过 12 MiB/)
  assert.throws(() => openAttachment('image', file('a.constructor', 1), 'chat'), /只支持 PNG/)
})

test('the result is read whatever the line endings and chunk borders', async () => {
  for (const newline of ['\n', '\r\n', '\r']) {
    const bytes = new TextEncoder().encode([': open', '', 'id: 1', 'event: result', 'data: {"text":', 'data:"é"}', '', ''].join(newline))
    for (const step of [1, 2, 7, bytes.length]) {
      const chunks = []
      for (let at = 0; at < bytes.length; at += step) chunks.push(bytes.subarray(at, at + step))
      assert.deepEqual(await read(...chunks), { text: 'é' }, `${JSON.stringify(newline)} in steps of ${step}`)
    }
  }
})

test('a stream without exactly one valid result is an error', async () => {
  await assert.rejects(read(': open\n\n', 'event: result\ndata: {}'), /提前结束/)
  await assert.rejects(read('data: {}\n\n'), /不支持的事件/)
  await assert.rejects(read('event: result\ndata: []\n\n'), /格式无效/)
  await assert.rejects(read(new Uint8Array([0xff, 0xfe])), /无效的 UTF-8/)
  await assert.rejects(readPlaygroundResult(response(['event: result\n', `data: "${'x'.repeat(50)}"\n\n`]), null, 40), /超过大小限制/)
  // Keep-alives do not count towards the size of the result.
  assert.deepEqual(await readPlaygroundResult(response([...Array(20).fill(': keep-alive\n\n'), 'event: result\ndata: {}\n\n']), null, 40), {})
  assert.deepEqual(await readPlaygroundResult(response([`${': keep-alive\n\n'.repeat(2)}event: result\ndata: {}\n\n`]), null, 40), {})
  await assert.rejects(readPlaygroundResult(response([': keep-alive\n\nevent: result\nda', `ta: {"a":"${'x'.repeat(20)}"}\n\n`]), null, 40), /超过大小限制/)
})

test('cancelling stops the read and is reported as a cancellation', async () => {
  const controller = new AbortController()
  let cancelled = false
  const pending = readPlaygroundResult(new Response(new ReadableStream({ cancel() { cancelled = true } })), controller.signal)
  controller.abort()
  await assert.rejects(pending, { name: 'AbortError' })
  assert.equal(cancelled, true)
  await assert.rejects(readPlaygroundResult(response(['event: result\ndata: {}\n\n']), controller.signal), { name: 'AbortError' })
})

test('small costs keep their digits and an unknown cost is not zero', () => {
  assert.deepEqual([undefined, 0, 4_200_000, 12, 1_234_567_890].map(formatTestCost), ['Cost 未知', 'Cost $0.0000', 'Cost $0.0042', 'Cost $0.00000001', 'Cost $1.23456789'])
  assert.equal(costParts({ output_tokens: 3 }), '未缓存输入 0 · 缓存命中 0 · 缓存写入 0 · 输出 3')
})

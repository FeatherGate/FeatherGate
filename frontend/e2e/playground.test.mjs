// Behaviour of the shipped Playground page: the exact request it sends for each API, the result
// stream it reads, and what survives navigation.
import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import { after, before, test } from 'node:test'
import { finished, result, sse } from './playground.fixture.mjs'
import { attempt, capabilities, group, key, list, NOW, paidRoute, route } from './admin.fixture.mjs'
import { launch, sentBy, until, withConsole } from './harness.mjs'

let browser
before(async () => { browser = await launch() })
after(() => browser?.close())

const SYSTEM = { role: 'system', content: 'You are a helpful assistant.' }
const PNG = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+aGKsAAAAASUVORK5CYII=', 'base64')
const PNG_URL = `data:image/png;base64,${PNG.toString('base64')}`
const AUDIO = Buffer.from('synthetic audio')

const media = capabilities({ input_image: 'supported', input_audio: 'supported' })
const imageRoute = route({ id: 22, route_alias: 'route-image', capabilities: capabilities({ output_image: 'supported' }) })
const geminiRoute = route({ id: 23, route_alias: 'route-gemini', provider_protocol: 'gemini' })

async function playground({ hash = '#/playground', reply = () => finished(), ...options }, body) {
  await withConsole(browser, {
    hash, now: NOW, ...options, routes: {
      'GET /routes': list(paidRoute({ capabilities: media }), imageRoute, geminiRoute), 'GET /model-groups': list(group({ routes: [route({ capabilities: media }), imageRoute] })), 'GET /keys': list(key()),
      'POST /tools/playground': reply, ...options.routes,
    },
  }, async ({ page, requests, settled }) => {
    const form = page.locator('.playground-form')
    const output = page.locator('.playground-output')
    const send = form.locator('button[type=submit]')
    const field = name => form.locator('input, select, textarea').and(form.getByLabel(name))
    await until(async () => assert.notEqual(await form.locator('select[required]').inputValue().catch(() => 'temporary'), ''))
    await body({
      page, form, output, requests, settled, field, send,
      choose: name => form.getByRole('radio', { name, exact: true }).check(),
      open: () => form.locator('.advanced-fields summary').click(),
      submit: async () => {
        const request = await sentBy(requests, 'POST /tools/playground', () => send.click())
        // Without it the gateway answers in plain JSON, and nothing keeps a long run connected.
        assert.equal(request.headers.accept, 'text/event-stream')
        await until(async () => assert.equal(await send.isEnabled(), true))
        return request
      },
      attach: (accept, file) => form.locator(`input[type=file][accept^="${accept}"]`).setInputFiles(file),
      error: () => form.locator('.form-error').textContent(),
    })
  })
}

test('a default chat request sends only what is set, over the keep-alive stream', () => playground({}, async ({ field, submit, requests }) => {
  await field('用户消息').fill('hello')
  assert.deepEqual((await submit()).body, {
    api: 'chat', target_type: 'group', target_id: 51,
    request: { model: 'general-chat', stream: true, stream_options: { include_usage: true }, messages: [SYSTEM, { role: 'user', content: 'hello' }] },
  })
  assert.equal(requests.filter(request => request.path === '/routes').length, 1)
}))

test('chat controls override conflicting advanced JSON', () => playground({ hash: '#/playground?route=21' }, async ({ field, submit, open, form }) => {
  await field('以下游 Key 身份测试').selectOption({ label: 'alice' })
  await field('历史消息 JSON').fill('[{"role":"assistant","content":"before"}]')
  await field('系统提示词').fill('')
  await field('用户消息').fill('hello')
  await field('Temperature').fill('0.2')
  await field('Top P').fill('0.9')
  await field('Max Tokens').fill('64')
  // The route declares low and high only.
  assert.deepEqual(await field('思考强度').locator('option').allTextContents(), ['默认', 'low', 'high'])
  await field('思考强度').selectOption('high')
  await form.getByRole('checkbox', { name: /上游流式输出/ }).uncheck()
  await open()
  await field('Tools JSON').fill('[{"type":"function","function":{"name":"weather"}}]')
  await field('工具选择').fill('auto')
  await field('高级参数 JSON').fill('{"seed":42,"temperature":1.5,"model":"other","modalities":["audio"]}')
  assert.deepEqual((await submit()).body, {
    api: 'chat', key_id: 11, target_type: 'route', target_id: 21,
    request: {
      seed: 42, temperature: 0.2, top_p: 0.9, max_tokens: 64, model: 'route-alpha', stream: false, tools: [{ type: 'function', function: { name: 'weather' } }], tool_choice: 'auto',
      messages: [{ role: 'assistant', content: 'before' }, { role: 'user', content: 'hello' }], reasoning_effort: 'high',
    },
  })
}))

test('chat attaches images and audio as content blocks', () => playground({ hash: '#/playground?route=21' }, async ({ submit, attach, form }) => {
  await attach('.png', { name: 'photo.png', mimeType: 'image/png', buffer: PNG })
  await attach('.wav', { name: 'voice.wav', mimeType: 'audio/wav', buffer: AUDIO })
  await form.getByAltText('待发送图像预览').waitFor()
  await form.locator('audio').waitFor()
  assert.deepEqual((await submit()).body.request.messages, [SYSTEM, { role: 'user', content: [
    { type: 'image_url', image_url: { url: PNG_URL, detail: 'auto' } },
    { type: 'input_audio', input_audio: { data: AUDIO.toString('base64'), format: 'wav' } },
  ] }])
}))

test('Responses uses its own envelope', () => playground({ hash: '#/playground?route=21', reply: () => finished({ api: 'responses' }) }, async ({ field, submit, choose, open }) => {
  await choose('Responses')
  await field('历史消息 JSON').fill('[{"role":"user","content":"before"}]')
  await field('用户消息').fill('hello')
  await field('Max Tokens').fill('64')
  await field('推理摘要').selectOption('auto')
  await field('输出详略').selectOption('low')
  await field('在上游保存响应').check()
  await field('previous_response_id').fill('resp_1')
  await field('思考强度').selectOption('low')
  await open()
  await field('高级参数 JSON').fill('{"messages":[],"max_tokens":5,"reasoning_effort":"max","text":{"format":{"type":"text"}},"metadata":{"a":"b"}}')
  assert.deepEqual((await submit()).body, {
    api: 'responses', target_type: 'route', target_id: 21,
    request: {
      metadata: { a: 'b' }, model: 'route-alpha', stream: true, instructions: SYSTEM.content, max_output_tokens: 64, reasoning: { effort: 'low', summary: 'auto' },
      text: { format: { type: 'text' }, verbosity: 'low' }, store: true, previous_response_id: 'resp_1',
      input: [{ role: 'user', content: 'before' }, { role: 'user', content: [{ type: 'input_text', text: 'hello' }] }],
    },
  })
}))

test('transcription sends the file with its original name and few parameters', () => playground({
  hash: '#/playground?route=21', reply: () => finished({ api: 'transcriptions', usage: { quality: 'real', audio_duration_ms: 90_000 }, cost_nano: 9_000_000 }),
}, async ({ field, submit, choose, attach, send, error, output }) => {
  await choose('转写')
  assert.equal(await field('Temperature').count(), 0)
  await send.click()
  assert.equal(await error(), '请选择音频文件')
  await attach('.wav', { name: 'meeting.m4a', mimeType: 'audio/mp4', buffer: AUDIO })
  await field('提示词（可选）').fill('names')
  await field('语言').fill('zh')
  await field('返回格式').selectOption('text')
  assert.deepEqual((await submit()).body, {
    api: 'transcriptions', target_type: 'route', target_id: 21,
    request: { model: 'route-alpha', prompt: 'names', language: 'zh', response_format: 'text', file: { data: AUDIO.toString('base64'), filename: 'meeting.m4a', content_type: 'audio/mp4' } },
  })
  assert.match(await output.locator('.usage-line').textContent(), /音频 90\.0 秒.*Cost \$0\.0090/)
}))

test('Decisions sends questions and shows the answers', () => playground({
  hash: '#/playground?route=21',
  reply: () => finished({ api: 'decisions', text: '', answers: [
    { type: 'choice', name: 'category', choice: '物理', confidence: 0.8, probabilities: [{ value: '化学', probability: 0.2 }, { value: '物理', probability: 0.8 }] },
    { type: 'predicate', name: 'has_formula', probability: 0.25, confidence: 0.75 },
    { name: 'topic', value: 'tech' },
  ] }),
}, async ({ form, field, submit, choose, output, send, error }) => {
  await choose('Decisions')
  await field('输入内容').fill('E=mc^2')
  await send.click()
  assert.equal(await error(), '问题 JSON 不是合法 JSON')
  await form.getByRole('button', { name: '插入示例' }).click()
  const { body } = await submit()
  assert.deepEqual(body, {
    api: 'decisions', target_type: 'route', target_id: 21, request: { model: 'route-alpha', input: 'E=mc^2', questions: [
      { type: 'choice', name: 'category', instructions: '这条输入属于哪一类？', choices: [{ value: '物理' }, { value: '化学' }, { value: '其他' }] },
      { type: 'predicate', name: 'has_formula', instructions: '输入里是否包含公式？' },
    ] },
  })
  assert.deepEqual(await output.locator('.gw-playground-decisions tbody tr').evaluateAll(rows => rows.map(row => [...row.cells].map(cell => cell.textContent))), [
    ['category', '选择', '物理物理 80% · 化学 20%', '80%'], ['has_formula', '判断', '否 75%', '75%'],
    ['topic', '—', '{"name":"topic","value":"tech"}', '—'],
  ])
}))

test('image output offers capable targets only and shows a downloadable image', () => playground({
  hash: '#/playground?route=22&output=image', reply: () => finished({ text: '', images: [{ url: PNG_URL, mime_type: 'image/png' }], actual_route: 'route-image' }),
}, async ({ page, form, field, submit, output, send, error }) => {
  assert.deepEqual(await field('目标').locator('option:not([disabled])').allTextContents(), ['route-image · provider-one'])
  assert.equal(await form.getByRole('radio', { name: '临时 URL' }).isDisabled(), true)
  await send.click()
  assert.equal(await error(), '请输入要生成的图片描述')
  await field('图片描述').fill('a flower')
  await field('画面比例').selectOption('16:9')
  await field('图片尺寸').selectOption('2K')
  assert.deepEqual((await submit()).body, {
    api: 'chat', target_type: 'route', target_id: 22,
    request: { model: 'route-image', stream: false, messages: [SYSTEM, { role: 'user', content: 'a flower' }], modalities: ['image'], image_config: { aspect_ratio: '16:9', image_size: '2K' } },
  })
  const [download] = await Promise.all([page.waitForEvent('download'), output.getByRole('link', { name: '下载图片' }).click()])
  assert.equal(download.suggestedFilename(), 'playground-image-1.png')
  assert.deepEqual(await readFile(await download.path()), PNG)
}))

test('a temporary target sends its own credentials and limits the API choice to OpenAI', () => playground({}, async ({ form, field, submit, choose }) => {
  await choose('Responses')
  await choose('临时 URL')
  await field('URL 预设').selectOption({ label: 'Google Gemini 官方' })
  assert.equal(await field('Base URL').inputValue(), 'https://generativelanguage.googleapis.com/v1beta')
  assert.equal(await form.getByRole('radio', { name: 'Chat Completions' }).isChecked(), true)
  assert.equal(await form.getByRole('radio', { name: 'Responses', exact: true }).isDisabled(), true)
  await field('Base URL').fill('https://two.invalid/v1')
  assert.equal(await field('URL 预设').inputValue(), 'custom')
  await field('上游模型').fill('temporary-model')
  await field('临时 API Key').fill('synthetic-key')
  const warning = form.getByText(/目标服务器已更改/)
  await field('Base URL').fill('https://two.invalid:443/v2')
  assert.equal(await warning.count(), 0)
  await field('Base URL').fill('https://three.invalid/v1')
  await warning.waitFor()
  assert.equal(await field('临时 API Key').inputValue(), 'synthetic-key')
  await field('Base URL').fill('https://two.invalid/v1')
  assert.equal(await warning.count(), 0)
  await field('用户消息').fill('hello')
  assert.deepEqual((await submit()).body, {
    api: 'chat', target_type: 'temporary', base_url: 'https://two.invalid/v1', api_key: 'synthetic-key', protocol: 'gemini',
    request: { model: 'temporary-model', stream: true, stream_options: { include_usage: true }, messages: [SYSTEM, { role: 'user', content: 'hello' }] },
  })
}))

test('a result shows usage, cost, upstream request and can continue the conversation', () => playground({
  reply: () => finished({
    run_as_key: 'alice', cost_nano: 4_200_000, usage: { input_tokens: 1200, output_tokens: 300, cached_input_tokens: 800, service_tier: 'default', quality: 'real' },
    cost_breakdown: { uncached_input_tokens: 400, cached_input_tokens: 800, cache_write_tokens: 0, audio_input_tokens: 0, output_tokens: 300, audio_duration_ms: 0, long_context: false },
    upstream_requests: [{ ordinal: 1, method: 'POST', url: 'https://one.invalid/v1/chat/completions', body: { model: 'upstream-alpha' } }],
  }),
}, async ({ field, submit, output }) => {
  await field('以下游 Key 身份测试').selectOption({ label: 'alice' })
  await field('用户消息').fill('hello')
  assert.equal((await submit()).body.key_id, 11)
  assert.equal(await output.locator('.response-content pre').textContent(), 'synthetic answer')
  assert.equal(await output.locator('.usage-line').textContent(), 'Input 1200Output 300real缓存命中 800defaultCost $0.0042未缓存输入 400 · 缓存命中 800 · 缓存写入 0 · 输出 300')
  assert.match(await output.textContent(), /以 Key「alice」身份/)
  assert.match(await output.textContent(), /https:\/\/one\.invalid\/v1\/chat\/completions/)
  const append = output.getByRole('button', { name: '把本轮加入历史' })
  await append.click()
  assert.equal(await append.isDisabled(), true)
  assert.deepEqual(JSON.parse(await field('历史消息 JSON').inputValue()), [{ role: 'user', content: 'hello' }, { role: 'assistant', content: 'synthetic answer' }])
}))

// The gateway reports the diagnostics of the final attempt as those of the request.
const rejected = { version: 1, request_outcome: 'failed', error_source: 'upstream', error_code: 'upstream_http_error', provider_error_message: 'synthetic upstream failure' }

test('a failed run explains the upstream error and keeps its attempts', () => playground({
  reply: () => finished({
    success: false, http_status: 502, text: '', error: 'all_routes_failed', actual_route: undefined,
    diagnostics: rejected, attempts: [attempt({ status: 'failed', http_status: 500, diagnostics: rejected })],
  }),
}, async ({ field, submit, output }) => {
  await field('用户消息').fill('hello')
  await submit()
  assert.equal(await output.locator('.response-content pre').textContent(), 'HTTP 500 · synthetic upstream failure')
  assert.equal(await output.locator('.panel-header h2').textContent(), '失败')
  assert.equal(await output.locator('.diagnostic-attempt-list > li').count(), 1)
}))

test('the result stream may be split anywhere, and every broken ending is an error', async () => {
  const payload = JSON.stringify(result({ text: '分段结果' }))
  const bytes = Buffer.from(`: keep-alive\r\n\r\nevent: result\r\ndata: ${payload}\r\n\r\n`)
  const split = bytes.indexOf(Buffer.from('分')) + 1 // inside a multi-byte character
  const cases = [
    [() => sse(bytes.subarray(0, split), bytes.subarray(split, -3), bytes.subarray(-3)), null],
    [() => sse(': keep-alive\n\n'), 'Playground 连接提前结束，未收到最终结果；请查看请求日志后再决定是否重新测试。'],
    [() => sse('event: other\ndata: {}\n\n'), 'Playground SSE 返回了不支持的事件，未取得最终结果。'],
    [() => sse('event: result\ndata: {broken\n\n'), 'Playground SSE 最终结果不是有效的 JSON。'],
    [() => ({ status: 403, body: { error: { message: 'API key is not allowed to use this model', code: 'model_not_allowed' } } }), 'API key is not allowed to use this model'],
  ]
  let current
  await playground({ reply: () => current() }, async ({ field, submit, output, error }) => {
    await field('用户消息').fill('hello')
    for (const [reply, message] of cases) {
      current = reply
      await submit()
      if (message) assert.equal(await error(), message)
      else assert.equal(await output.locator('.response-content pre').textContent(), '分段结果')
    }
  })
})

test('invalid input is rejected before anything is sent', () => playground({}, async ({ field, send, error, open, requests, attach }) => {
  await send.click()
  assert.equal(await error(), '请输入文字，或选择图像/语音文件')
  await field('用户消息').fill('hello')
  await field('历史消息 JSON').fill('{}')
  await send.click()
  assert.equal(await error(), '历史消息 JSON 必须是数组')
  await field('历史消息 JSON').fill('null')
  await send.click()
  assert.equal(await error(), '历史消息 JSON 必须是数组')
  await field('历史消息 JSON').fill('')
  await open()
  await field('高级参数 JSON').fill('{')
  await send.click()
  assert.equal(await error(), '高级参数 JSON 不是合法 JSON')
  await attach('.wav', { name: 'voice.flac', mimeType: 'audio/flac', buffer: AUDIO })
  assert.equal(await error(), '只支持 WAV 或 MP3 音频文件')
  assert.equal(requests.some(request => request.method === 'POST'), false)
}))

test('on a narrow window a new result scrolls into view', () => playground({ viewport: { width: 390, height: 800 } }, async ({ field, submit, output }) => {
  await field('用户消息').fill('hello')
  await submit()
  await until(async () => assert.ok(Math.abs(await output.evaluate(panel => panel.getBoundingClientRect().top)) < 120))
}))

test('a result that arrived on another page scrolls into view on return', () => {
  let release
  const gate = new Promise(done => { release = done })
  return playground({ viewport: { width: 390, height: 800 }, reply: async () => { await gate; return finished() } }, async ({ page, field, send, output, requests, settled }) => {
    const nav = async name => {
      await page.getByRole('button', { name: '打开导航' }).click()
      await page.getByRole('navigation', { name: '主导航' }).getByRole('button', { name }).click()
    }
    await field('用户消息').fill('hello')
    await sentBy(requests, 'POST /tools/playground', () => send.click())
    await nav('API 探测')
    await page.getByRole('heading', { name: 'API 探测' }).waitFor()
    release()
    await settled()
    await nav('Playground')
    await until(async () => assert.ok(Math.abs(await output.evaluate(panel => panel.getBoundingClientRect().top)) < 120))
  })
})

test('a result read on a wide window scrolls into view once the page is reopened on a narrow one', () => playground({}, async ({ page, field, submit, output, settled }) => {
  const nav = name => page.getByRole('navigation', { name: '主导航' }).getByRole('button', { name }).click()
  await field('用户消息').fill('hello')
  await submit()
  await nav('API 探测')
  await page.getByRole('heading', { name: 'API 探测' }).waitFor()
  await page.setViewportSize({ width: 1040, height: 800 })
  await nav('Playground')
  await settled()
  await until(async () => assert.ok(Math.abs(await output.evaluate(panel => panel.getBoundingClientRect().top)) < 120))
}))

test('a result read on a wide window scrolls into view when the menu is opened on a narrow one, and only once', () => playground({}, async ({ page, field, submit, output, settled }) => {
  const top = () => output.evaluate(panel => panel.getBoundingClientRect().top)
  await field('用户消息').fill('hello')
  await submit()
  await settled()
  await page.evaluate(() => new Promise(done => setTimeout(done, 100))) // the page looks for a result in a later frame
  await page.setViewportSize({ width: 390, height: 844 })
  assert.ok(await top() > 844)
  await page.getByRole('button', { name: '打开导航' }).click()
  await until(async () => assert.ok(Math.abs(await top()) < 120))
  await page.locator('.drawer-backdrop').click({ position: { x: 380, y: 400 } })
  await page.evaluate(() => scrollTo({ top: 0, behavior: 'instant' }))
  await page.getByRole('button', { name: '打开导航' }).click()
  await page.evaluate(() => new Promise(done => setTimeout(done, 300)))
  assert.ok(await top() > 844)
}))

test('an empty audio attachment is kept for server validation', () =>
  playground({ hash: '#/playground?route=21' }, async ({ field, submit, attach }) => {
    await field('用户消息').fill('hello')
    await attach('.wav', { name: 'empty.wav', mimeType: 'audio/wav', buffer: Buffer.alloc(0) })
    assert.deepEqual((await submit()).body.request.messages.at(-1).content, [
      { type: 'text', text: 'hello' }, { type: 'input_audio', input_audio: { data: '', format: 'wav' } },
    ])
  }))

test('phone users can see a validation failure next to the sticky send button', () =>
  playground({ viewport: { width: 390, height: 844 } }, async ({ send, form }) => {
    await send.tap()
    const error = await form.getByRole('alert').boundingBox()
    assert.ok(error.y >= 0 && error.y + error.height <= 844)
    assert.ok((await send.boundingBox()).y >= error.y + error.height)
  }))

test('an empty image file is sent, so the gateway refuses it instead of answering without it', () => playground({ hash: '#/playground?route=21' }, async ({ field, submit, attach, form }) => {
  await field('用户消息').fill('hello')
  await attach('.png', { name: 'empty.png', mimeType: 'image/png', buffer: Buffer.alloc(0) })
  await until(async () => assert.match(await form.textContent(), /empty\.png/))
  assert.deepEqual((await submit()).body.request.messages.at(-1).content, [{ type: 'text', text: 'hello' }, { type: 'image_url', image_url: { url: 'data:image/png;base64,', detail: 'auto' } }])
}))

test('leaving and returning keeps the form and result, and reloads the targets', () => playground({
  hash: '#/playground?route=21', routes: { 'POST /tools/probe': () => ({ body: { attempts: [] } }) },
}, async ({ page, field, submit, output, requests }) => {
  await field('用户消息').fill('keep me')
  await submit()
  const loads = () => requests.filter(request => ['/routes', '/model-groups', '/keys'].includes(request.path)).length
  assert.equal(loads(), 3)
  const nav = name => page.getByRole('navigation', { name: '主导航' }).getByRole('button', { name }).click()
  await nav('API 探测')
  await page.getByRole('heading', { name: 'API 探测' }).waitFor()
  await nav('Playground')
  assert.equal(await field('用户消息').inputValue(), 'keep me')
  assert.equal(await field('目标').inputValue(), '21')
  assert.equal(await output.locator('.response-content pre').textContent(), 'synthetic answer')
  await until(() => assert.equal(loads(), 6))
}))

test('switching from transcription flags audio over the Chat limit before sending', () =>
  playground({ hash: '#/playground?route=21' }, async ({ choose, form, send, attach, requests, error }) => {
    await choose('转写')
    await attach('.wav', { name: 'large.wav', mimeType: 'audio/wav', buffer: Buffer.alloc(12 * 1024 * 1024 + 1) })
    await choose('Chat Completions')
    await form.getByRole('status').filter({ hasText: /12 MiB/ }).waitFor()
    await send.click()
    assert.match(await error(), /12 MiB/)
    assert.equal(requests.some(request => request.method === 'POST'), false)
  }))

test('an attachment being read cannot be silently omitted and a read failure allows another choice', () =>
  playground({}, async ({ page, field, send, attach, requests, error }) => {
    await field('用户消息').fill('with an image')
    await page.evaluate(() => {
      const read = File.prototype.arrayBuffer
      File.prototype.arrayBuffer = function () {
        if (this.name !== 'unreadable.png') return read.call(this)
        return new Promise((_, reject) => { window.failRead = () => reject(new Error('read failed')) })
      }
    })
    await attach('.png', { name: 'unreadable.png', mimeType: 'image/png', buffer: PNG })
    assert.equal(await send.isDisabled(), true)
    await field('Temperature').press('Enter')
    assert.equal(requests.some(request => request.method === 'POST'), false)
    await page.evaluate(() => window.failRead())
    await until(async () => assert.equal(await send.isEnabled(), true))
    assert.match(await error(), /read failed/)
    await attach('.png', { name: 'valid.png', mimeType: 'image/png', buffer: PNG })
    await until(async () => assert.equal(await send.isEnabled(), true))
  }))

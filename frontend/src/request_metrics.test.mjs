import assert from 'node:assert/strict'
import test from 'node:test'
import * as diagnostics from './diagnostics.ts'
import { setup } from './test/setup.mjs'

test('request details never restore a synthesized raw TPS', () => {
  const synthesized = diagnostics.normalizeRequestRecord({ tps: 9000, tps_quality: 'real', attempts: [{ parameter_changes: ['retried with stream=false and synthesized downstream SSE'] }] })
  assert.deepEqual([synthesized.tps, synthesized.tps_quality, synthesized.delivery_mode], [null, 'unknown', 'nonstream_synthesized'])
  assert.equal(diagnostics.tpsPresentation(synthesized).value, '—')
  assert.match(diagnostics.tpsPresentation(synthesized).description, /旧数值已隐藏/)
  const native = diagnostics.normalizeRequestRecord({ tps: 24, tps_quality: 'approximate', delivery_mode: 'native_stream', tps_basis: 'output_arrival', attempts: [] })
  assert.deepEqual([native.tps, native.tps_quality, native.tps_basis], [24, 'approximate', 'output_arrival'])
  assert.equal(diagnostics.tpsPresentation(native).label, 'TPS 近似')
})

test('Playground consumes TPS projection and labels arrival, burst, and explicit nonstream accurately', async () => {
  let payload = { success: true, duration_ms: 1000, ttft_ms: 100, tps: 22, tps_quality: 'approximate', delivery_mode: 'native_stream', tps_basis: 'output_arrival', usage: { output_tokens: 20, quality: 'real' }, text: 'Hello', attempts: [] }
  const page = await setup('./pages/PlaygroundPage.vue', async () => payload)
  page.prompt.user = 'Hello'
  page.targetMode.value = 'temporary'
  page.temporary.model = 'example'
  const tps = () => diagnostics.tpsPresentation(page.result.value, !page.result.value.stream_requested)
  await page.submit()
  assert.equal(page.error.value, '')
  assert.equal(page.result.value.tps, 22)
  assert.equal(page.result.value.tps_quality, 'approximate')
  assert.equal(page.result.value.delivery_mode, 'native_stream')
  assert.equal(page.result.value.tps_basis, 'output_arrival')
  assert.equal(page.result.value.stream_requested, true)
  assert.equal(tps().label, 'TPS 近似')

  payload = { ...payload, tps: undefined, tps_quality: 'unknown', diagnostics: { version: 1, stream: { timing_version: 1, output_events: 1, output_first_ms: 100, output_last_ms: 100 } } }
  await page.submit()
  assert.equal(page.result.value.tps, null)
  assert.equal(tps().label, 'TPS 不可测')
  assert.equal(tps().value, '—')

  payload = { ...payload, delivery_mode: 'nonstream_synthesized', tps: 1156, tps_quality: 'real', tps_basis: 'unknown' }
  await page.submit()
  assert.equal(page.result.value.tps, null)
  assert.equal(page.result.value.delivery_mode, 'nonstream_synthesized')
  assert.match(tps().description, /不是实时流式/)
  assert.equal(diagnostics.timingLabel(page.result.value.delivery_mode), '完整结果等待')

  page.prompt.stream = false
  payload = { success: true, duration_ms: 1000, tps: 20, tps_quality: 'approximate', text: 'Hello', attempts: [] }
  await page.submit()
  assert.equal(page.result.value.stream_requested, false)
  assert.equal(tps().label, 'TPS 全程平均（近似）')
  assert.equal(tps().value, '20.00 tokens/s')

  payload = { ...payload, tps_quality: 'unknown' }
  await page.submit()
  assert.equal(tps().label, 'TPS 未记录')
  assert.equal(tps().value, '—')
})

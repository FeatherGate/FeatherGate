import assert from 'node:assert/strict'
import test from 'node:test'
import { defaultPrices, documentedPricing, pricePayload, priceNotes } from './pricing.ts'
import { createPayload, newRouteForm, routeForm, updatePayload } from './routeForm.ts'

const capabilities = { chat: 'supported', input_text: 'supported', output_text: 'supported', streaming: 'supported', tools: 'unknown', reasoning: 'unknown', input_image: 'unknown', input_audio: 'unknown', output_image: 'unknown' }
const model = { id: 41, upstream_model: 'alpha', capabilities, context_window_tokens: 128000, max_output_tokens: null, supported_reasoning_efforts: ['low', 'high'], reasoning_effort_map: { high: 'max' } }
const route = (values = {}) => ({
  id: 21, provider_model_id: 41, route_alias: 'alpha', enabled: true, public_visible: false, cost_type: 'unknown', ...model, capability_overrides: {},
  metadata_sources: { context_window: 'manual', max_output: 'upstream', reasoning_efforts: 'manual', reasoning_effort_map: 'manual' }, ...values,
})

test('prices are stored exactly, and an invalid one names its field', () => {
  const form = { ...defaultPrices(model), cost_type: 'paid', input_price: '0.15', output_price: '' }
  form.extended_pricing.long_context_input_multiplier_milli = '1.5'
  form.extended_pricing.cached_input_price_nano = '0'
  assert.deepEqual(pricePayload(form), { cost_type: 'paid', input_price_nano: 150_000_000, output_price_nano: null, pricing: { cached_input_price_nano: 0, long_context_input_multiplier_milli: 1500 } })
  for (const [key, value, message] of [['long_context_threshold_tokens', '0', /长上下文阈值.*正整数/], ['long_context_threshold_tokens', '1.5', /正整数/], ['cached_input_price_nano', '-1', /缓存命中.*非负数/], ['audio_minute_price_nano', 'abc', /非负数/]]) {
    assert.throws(() => pricePayload({ ...form, extended_pricing: { ...form.extended_pricing, [key]: value } }), message)
  }
  assert.deepEqual(pricePayload({ ...form, cost_type: 'free' }), { cost_type: 'free', input_price_nano: null, output_price_nano: null, pricing: {} })
})

test('documented prices apply only to exactly this model and never turn missing prices into free', () => {
  const documented = { source: 'official_documentation', model: 'alpha', unit: 'usd_per_million_tokens', cost_type: 'paid', input_price_nano: 1e9, output_price_nano: 0 }
  const priced = values => ({ ...model, metadata: { gateway_documented_pricing: { ...documented, ...values } } })
  assert.equal(documentedPricing(priced()).kind, 'tokens')
  for (const values of [{ model: 'alpha-mini' }, { source: 'guess' }, { input_price_nano: 0 }, { output_price_nano: undefined }, { unit: 'usd_per_minute' }]) {
    assert.equal(documentedPricing(priced(values)), null)
    assert.equal(defaultPrices(priced(values)).cost_type, 'unknown')
  }
  assert.equal(documentedPricing(priced({ unit: 'usd_per_minute', audio_minute_price_nano: 6e6 })).kind, 'minutes')
})

test('an untouched route keeps manual values and leaves the rest inherited', () => {
  const body = updatePayload(routeForm(route()), route(), {})
  assert.equal(body.context_window_tokens, 128000)
  assert.equal(body.max_output_tokens, null)
  assert.deepEqual(body.supported_reasoning_efforts, ['low', 'high'])
  assert.deepEqual(body.reasoning_effort_map, { high: 'max' })
})

test('restored fields are inherited and edited ones are stored, even when equal to the upstream', () => {
  const form = { ...routeForm(route()), tools: 'supported', max_output_tokens: 4096, supported_reasoning_efforts: ['low'] }
  const body = updatePayload(form, route(), { tools: 'manual', text_conversation: 'manual', max_output_tokens: 'manual', context_window_tokens: 'upstream', reasoning_efforts: 'manual', reasoning_effort_map: 'manual' })
  assert.deepEqual([body.context_window_tokens, body.max_output_tokens, body.supported_reasoning_efforts, body.reasoning_effort_map], [null, 4096, ['low'], { low: 'low' }])
  assert.deepEqual([body.capability_overrides.tools, body.capability_overrides.chat, body.capability_overrides.streaming], ['supported', 'supported', null])
  assert.throws(() => updatePayload({ ...form, max_output_tokens: 1.5 }, route(), { max_output_tokens: 'manual' }), /正整数/)
})

test('a new route stores only what differs from discovery', () => {
  const form = newRouteForm(model)
  const same = createPayload(form, model, false)
  assert.deepEqual([same.context_window_tokens, same.max_output_tokens, same.supported_reasoning_efforts, same.reasoning_effort_map], [null, null, null, null])
  assert.ok(Object.values(same.capability_overrides).every(value => value === null))
  form.supported_reasoning_efforts = []
  form.max_output_tokens = 100
  const changed = createPayload(form, model, true)
  assert.deepEqual([changed.max_output_tokens, changed.supported_reasoning_efforts, changed.reasoning_effort_map, changed.capability_overrides.chat], [100, [], null, 'supported'])
})

test('a level without a checkbox is neither kept nor taken for a change', () => {
  const listed = { ...model, supported_reasoning_efforts: ['default', 'high'], reasoning_effort_map: {} }
  const form = newRouteForm(listed)
  assert.equal(createPayload(form, listed, false).supported_reasoning_efforts, null)
  form.supported_reasoning_efforts = form.supported_reasoning_efforts.filter(effort => effort !== 'high')
  assert.deepEqual(createPayload(form, listed, false).supported_reasoning_efforts, [])
})

test('price notes name long-context multipliers, with 1 for an unknown one', () => {
  assert.deepEqual(priceNotes(route({ cost_type: 'paid', pricing: { audio_minute_price_nano: 6e6, long_context_threshold_tokens: 200000, long_context_input_multiplier_milli: 2000 } })), ['音频 $0.006/分钟', '>200K ×2 / ×1'])
})

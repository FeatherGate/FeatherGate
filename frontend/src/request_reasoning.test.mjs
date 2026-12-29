import assert from 'node:assert/strict'
import test from 'node:test'
import * as Vue from 'vue'
import { renderToString } from '@vue/server-renderer'
import * as diagnostics from './diagnostics.ts'
import * as trace from './reasoningTrace.ts'

import { compilePage as component } from './test/setup.mjs'

// The SSR harness stubs child components. Verify the prop sent to the
// on-demand explanation separately from the always visible trace.
function helpText(view, props) {
  const render = view.setup(props, { expose() {} })
  const visit = node => node?.type?.file === './components/SettingHelp.vue'
    ? [node.props.text]
    : Array.isArray(node?.children) ? node.children.flatMap(visit) : []
  return visit(render({}, [])).join('\n')
}

const requestEvidence = {
  version: 1, received_effort: 'low', policy_mode: 'force', policy_scope: 'model', policy_effort: 'max', effective_effort: 'max',
}

test('missing/null historical reasoning remains unknown and empty effort preserves the default meaning', () => {
  for (const raw of [{}, { reasoning: null, reasoning_tokens: null }, { reasoning: { version: 2 } }]) {
    const request = diagnostics.normalizeRequestRecord(raw)
    assert.equal(request.reasoning, undefined)
    assert.equal(request.reasoning_tokens, null)
  }
  const empty = diagnostics.normalizeRequestRecord({ reasoning: { ...requestEvidence, received_effort: '', effective_effort: '', policy_mode: 'follow' }, reasoning_tokens: 0 })
  assert.equal(empty.reasoning.received_effort, '')
  assert.equal(empty.reasoning.effective_effort, '')
  assert.equal(empty.reasoning_tokens, 0)
  for (const invalid of [-1, '0', NaN, Infinity]) assert.equal(diagnostics.normalizeRequestRecord({ reasoning_tokens: invalid }).reasoning_tokens, null)
})

test('a request record keeps the server policy snapshot, its attempts and unknown thinking tokens', () => {
  const request = diagnostics.normalizeRequestRecord({ id: 'r1', reasoning: requestEvidence, reasoning_tokens: null, attempts: [{ ordinal: 1, reasoning: { input_effort: 'max', mapped_effort: 'high', dispatch_state: 'dispatch_attempted', parameters: { reasoning_effort: 'high' } } }] })
  assert.deepEqual(request.reasoning, requestEvidence)
  assert.equal(request.reasoning_tokens, null)
  assert.deepEqual(request.attempts[0].reasoning.parameters, { reasoning_effort: 'high' })
})

const attempt = (values, state = 'success') => ({ route_alias: 'alias', status: state, reasoning: { input_effort: 'max', mapped_effort: 'max', dispatch_state: 'dispatch_attempted', capture_state: 'captured', parameters: { reasoning_effort: 'max' }, ...values } })
const traces = (...items) => diagnostics.normalizeAttempts(items)

test('the list names what was sent and why it differs from the request', () => {
  const list = (request, ...items) => { const result = trace.listTrace(request && { ...requestEvidence, ...request }, traces(...items)); return result && [result.text, ...result.tags.map(tag => `${tag.tone}: ${tag.text}`)] }
  assert.equal(list(undefined), null)
  assert.deepEqual(list({ policy_mode: 'follow', received_effort: 'max' }, attempt({})), ['max'])
  assert.deepEqual(list({}, attempt({})), ['low → max', 'neutral: Key 强制 max'])
  assert.deepEqual(list({ policy_mode: 'follow', received_effort: 'max' }, attempt({ route_effort: 'high', route_effort_rule: 'nearest', mapped_effort: 'xhigh', parameters: { reasoning_effort: 'xhigh' } })),
    ['max → xhigh', 'warn: Route 不支持 max，取最近档位', 'neutral: Route 映射 high→xhigh'])
  const omitted = attempt({ mapped_effort: '', parameters: {}, fallback: { requested_effort: 'max', effective_effort: '', reason_code: 'upstream_reasoning_rejected', reason: 'rejected', trigger_http_status: 400 } })
  assert.deepEqual(list({ policy_mode: 'follow', received_effort: 'max' }, omitted), ['max → 上游默认', 'warn: 未发送：上游拒绝该强度'])
  assert.equal(trace.finalAttemptTrace(traces(omitted)), '思考强度：请求 max · 未发送思考参数（上游默认） · 未发送原因：上游拒绝了该思考强度，已不带思考参数重试（HTTP 400）')
})

test('the trace follows the attempt that produced the answer, and an uncaptured body is not claimed as sent', () => {
  const failed = attempt({ parameters: { reasoning_effort: 'low' } }, 'failed')
  assert.match(trace.finalAttemptTrace(traces(attempt({}), failed)), /发送上游 max$/)
  assert.match(trace.finalAttemptTrace(traces(attempt({ dispatch_state: 'prepared' }, 'failed'), failed, attempt({ dispatch_state: 'not_sent' }, 'skipped'))), /发送上游 low/)
  assert.match(trace.finalAttemptTrace(traces(attempt({ dispatch_state: 'prepared' }, 'failed'))), /拟发送 max/)
  assert.match(trace.finalAttemptTrace(traces(attempt({ capture_state: 'unavailable' }))), /未捕获请求 body/)
  assert.equal(trace.finalAttemptTrace([]), '')
})

test('the request detail separates the request, the key policy and the value sent', async () => {
  const view = await component('./components/RequestReasoning.vue')
  const html = props => renderToString(Vue.createSSRApp(view, { attempts: [], ...props }))
  const evidence = { reasoning: { ...requestEvidence, received_parameters: { reasoning_effort: 'low' } }, attempts: traces(attempt({})) }
  const forced = await html(evidence)
  assert.match(helpText(view, evidence), /不代表上游内部执行强度/)
  for (const part of [/<dt>下游请求<\/dt><dd>low</, /是：max（模型设置）/, /<dt>发送上游<\/dt><dd>max</, /无（原样发送）/, /reasoning_effort = &quot;low&quot;/]) assert.match(forced, part)
  assert.match(await html({ reasoning: { ...requestEvidence, policy_mode: 'follow', received_effort: '' } }), /未指定.*否（跟随下游）.*未记录/s)
  const historical = await html({})
  assert.match(historical, /历史未记录/)
  assert.doesNotMatch(historical, /<dl/)
})

test('attempts render actual protocol parameters separately from mapped effort and dispatch evidence', async () => {
  const view = await component('./components/RequestAttemptList.vue')
  const parameters = {
    'generationConfig.thinkingConfig.thinkingLevel': 'HIGH',
    'generationConfig.thinkingConfig.thinkingBudget': 8192,
    'generationConfig.thinkingConfig.includeThoughts': false,
    'thinking.type': 'adaptive',
    'thinking.budget_tokens': 2048,
    'output_config.effort': 'max',
    'reasoning_effort': 'xhigh',
    'reasoning.effort': 'high',
    authorization: 'synthetic-must-not-render',
    prompt: 'synthetic-must-not-render',
  }
  const attempts = diagnostics.normalizeAttempts([{ route_alias: 'alias', reasoning: { input_effort: 'max', mapped_effort: 'high', protocol: 'gemini', upstream_model: 'model-version', dispatch_state: 'dispatch_attempted', capture_state: 'captured', parameters } }])
  const html = await renderToString(Vue.createSSRApp(view, { attempts }))
  assert.match(html, /已尝试发送/)
  assert.match(html, /Route 映射后/)
  assert.match(html, /gemini \/ model-version/)
  assert.match(html, /generationConfig\.thinkingConfig\.thinkingLevel = &quot;HIGH&quot;/)
  assert.match(html, /thinkingBudget = 8192/)
  assert.match(html, /includeThoughts = false/)
  assert.match(html, /output_config\.effort = &quot;max&quot;/)
  assert.match(html, /reasoning_effort = &quot;xhigh&quot;/)
  assert.match(helpText(view, { attempts }), /不代表上游内部执行强度/)
  assert.doesNotMatch(html, /synthetic-must-not-render/)
  assert.doesNotMatch(html, /上游已执行/)
})

test('attempt history, unavailable capture, prepared and not-sent states do not claim a send', async () => {
  const view = await component('./components/RequestAttemptList.vue')
  for (const [state, label] of [['not_sent', '未发送'], ['prepared', '已构造，尚未尝试发送'], ['dispatch_attempted', '已尝试发送']]) {
    const attempts = diagnostics.normalizeAttempts([{ reasoning: { input_effort: '', mapped_effort: '', dispatch_state: state, capture_state: 'unavailable', parameters: {} } }])
    const html = await renderToString(Vue.createSSRApp(view, { attempts }))
    assert.match(html, new RegExp(label))
    assert.match(html, /实际参数未捕获/)
    assert.match(html, /未传 \/ 上游默认/)
  }
  const historical = await renderToString(Vue.createSSRApp(view, { attempts: diagnostics.normalizeAttempts([{ reasoning: null }]) }))
  assert.match(historical, /历史未记录/)
  assert.doesNotMatch(historical, /未显式设置思考参数/)
  const empty = await renderToString(Vue.createSSRApp(view, { attempts: diagnostics.normalizeAttempts([{ reasoning: { input_effort: '', mapped_effort: '', dispatch_state: 'prepared', capture_state: 'captured', parameters: {} } }]) }))
  assert.match(empty, /请求 body 未显式设置思考参数（上游默认）/)
})

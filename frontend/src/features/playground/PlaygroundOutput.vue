<script setup lang="ts">
import { playgroundOutputText as t } from '../../i18n/messages/playgroundOutput.ts'
import { computed, ref, watch } from 'vue'
import RequestAttemptList from '../../components/RequestAttemptList.vue'
import RequestDiagnostics from '../../components/RequestDiagnostics.vue'
import RequestOutcome from '../../components/RequestOutcome.vue'
import NavIcon from '../../components/NavIcon.vue'
import SettingHelp from '../../components/SettingHelp.vue'
import StatusPill from '../../components/StatusPill.vue'
import { deliveryModeLabel, finalizedAttempt, httpStatusLabel, playgroundErrorText, requestOutcome, timingLabel, tpsPresentation } from '../../diagnostics.ts'
import { formatBytes, formatDuration } from '../../format.ts'
import { finalAttemptTrace } from '../../reasoningTrace.ts'
import { useReveal } from '../../reveal.ts'
import DecisionAnswers from './DecisionAnswers.vue'
import { playgroundAPILabel, type PlaygroundAPI } from './request.ts'
import { costParts, formatTestCost, type PlaygroundResult } from './result.ts'

const props = defineProps<{ result: PlaygroundResult | null; api: PlaygroundAPI; continued: boolean }>()
const emit = defineEmits<{ continue: [] }>()

const outcome = computed(() => (props.result ? requestOutcome(props.result.success, props.result.diagnostics) : undefined))
const tps = computed(() => tpsPresentation(props.result ?? {}, props.result?.stream_requested === false))
const finalAttempt = computed(() => finalizedAttempt(props.result?.attempts ?? []))
const trace = computed(() => finalAttemptTrace(props.result?.attempts ?? []))
const error = computed(() => (props.result && !props.result.success ? playgroundErrorText(props.result.error, props.result.diagnostics, finalAttempt.value?.upstream_status) : ''))
const imageError = computed(() => {
  const { result } = props
  if (result?.output_mode !== 'image' || result.images.length) return ''
  if (result.rejected_images) return t('imageInvalid')
  return result.success
    ? t('imageMissing')
    : t('imageFailed')
})
const continuable = computed(() => props.result?.turn && props.result.api === props.api)

const panel = ref<HTMLElement | null>(null)
const reveal = useReveal(panel)
watch(() => props.result, (result) => reveal(Boolean(result?.request_id || imageError.value)), { flush: 'post' })
</script>

<template>
  <section ref="panel" class="panel playground-output">
    <div v-if="!result" class="empty-panel"><span class="empty-mark"><NavIcon name="playground" /></span><strong>{{ t('waiting') }}</strong><p>{{ t('waitingHint') }}</p></div>
    <template v-else>
      <header class="panel-header"><div><p class="eyebrow">{{ t('response') }}</p><h2>{{ imageError ? t('imageIncomplete') : outcome?.label }}</h2></div><RequestOutcome :success="result.success" :diagnostics="result.diagnostics" :show-http="false" /></header>
      <div v-if="result.run_as_key || continuable" class="gw-playground-result-meta">
        <span v-if="result.run_as_key">{{ t('asKey', { name: result.run_as_key }) }}</span>
        <button v-if="continuable" type="button" class="button button--small button--secondary" :disabled="continued" @click="emit('continue')">{{ t('addToHistory') }}</button>
        <span v-if="continuable && continued" class="field-help" role="status">{{ t('historyAdded') }}</span>
      </div>
      <details class="debug-block gw-playground-identity">
        <summary>{{ t('identity') }}</summary>
        <dl class="gw-playground-identity-list">
          <div><dt>API</dt><dd>{{ playgroundAPILabel(result.api) }}</dd></div>
          <div v-if="result.request_id"><dt>{{ t('requestId') }}</dt><dd><code>{{ result.request_id }}</code></dd></div>
          <div><dt>{{ t('requestLog') }}</dt><dd><a class="text-button" href="#/requests">{{ t('viewLog') }}</a></dd></div>
        </dl>
      </details>
      <p v-if="trace" class="diagnostic-note reasoning-trace">{{ trace }}</p>
      <div class="result-metrics">
        <div><span>{{ t('simulatedHttp') }}<SettingHelp :label="t('simulatedHttp')" :text="t('httpHelp')" /></span><strong>{{ httpStatusLabel(result.http_status) }}</strong></div>
        <div><span>{{ t('actualRoute') }}</span><strong :title="result.actual_route">{{ result.actual_route ?? '—' }}</strong></div>
        <div><span>{{ t('fallbackCount') }}<SettingHelp :label="t('fallbackCount')" :text="t('fallbackHelp')" /></span><strong>{{ Math.max(0, result.attempts.length - 1) }}</strong></div>
        <div><span>{{ t('duration') }}</span><strong>{{ formatDuration(result.duration_ms) }}</strong></div>
        <div><span>{{ timingLabel(result.delivery_mode) }}</span><strong>{{ formatDuration(result.ttft_ms) }}</strong></div>
        <div><span>{{ tps.label }}<SettingHelp :label="tps.label" :text="tps.description" /></span><strong>{{ tps.value }}</strong></div>
      </div>
      <p class="diagnostic-note">{{ deliveryModeLabel(result.delivery_mode, !result.stream_requested) }}</p>
      <details class="playground-diagnostics">
        <summary>{{ t('diagnostics') }}</summary>
        <p class="diagnostic-note">{{ outcome?.description }}</p>
        <RequestDiagnostics :diagnostics="result.diagnostics" :delivery-mode="result.delivery_mode" :upstream-status="finalAttempt?.upstream_status"
          :downstream-status="result.http_status" :downstream-label="t('simulatedHttp')" :request-id="result.request_id" :error="result.error" show-downstream />
        <p class="diagnostic-note">{{ t('deliveryNote') }}</p>
      </details>
      <p v-if="imageError" class="form-error" role="alert">{{ imageError }}</p>
      <p v-else-if="result.rejected_images" class="inline-warning" role="status">{{ t('skippedImages', { count: result.rejected_images }) }}</p>
      <div v-if="result.images.length" class="generated-image-grid" :aria-label="t('generatedImages')">
        <figure v-for="(image, index) in result.images" :key="image.url" class="generated-image-card">
          <img :src="image.url" :alt="t('imageAlt', { index: index + 1 })">
          <figcaption><div><strong>{{ t('image', { index: index + 1 }) }}</strong><span>{{ image.mime_type.replace('image/', '').toUpperCase() }} · {{ formatBytes(image.bytes) }}</span></div><a class="button button--small button--secondary" :href="image.url" :download="image.filename">{{ t('download') }}</a></figcaption>
        </figure>
      </div>
      <DecisionAnswers v-if="result.api === 'decisions' && result.success" :answers="result.answers" />
      <div v-else-if="result.content || error || !result.images.length" class="response-content"><p class="eyebrow">{{ result.content || result.success ? t('modelResponse') : t('reason') }}</p><pre>{{ result.content || error || t('emptyBody') }}</pre></div>
      <div class="usage-line">
        <span>Input <strong>{{ result.usage.input_tokens ?? t('unknown') }}</strong></span>
        <span>Output <strong>{{ result.usage.output_tokens ?? t('unknown') }}</strong></span>
        <StatusPill :value="result.usage.quality" />
        <span v-if="result.usage.audio_duration_ms !== undefined">{{ t('audio', { seconds: (result.usage.audio_duration_ms / 1000).toFixed(1) }) }}</span>
        <span v-if="result.usage.cached_input_tokens">{{ t('cachedInput', { n: result.usage.cached_input_tokens }) }}</span>
        <span v-if="result.usage.service_tier">{{ result.usage.service_tier }}</span>
        <span class="gw-playground-cost">{{ formatTestCost(result.cost_nano) }}<SettingHelp :label="t('usageLabel')" :text="t('usageHelp')" /></span>
        <small v-if="result.cost_breakdown" class="gw-playground-breakdown">{{ costParts(result.cost_breakdown) }}</small>
      </div>
      <details v-if="result.upstream_requests.length" class="debug-block gw-playground-upstream">
        <summary>{{ t('upstreamRequests') }}</summary>
        <div v-for="(request, index) in result.upstream_requests" :key="index"><p class="mono">#{{ request.ordinal }} {{ request.method }} {{ request.url }}</p><pre>{{ JSON.stringify(request.body, null, 2) }}</pre></div>
      </details>
      <details v-if="result.attempts.length" class="playground-attempts"><summary>{{ t('attempts', { count: result.attempts.length }) }}</summary><RequestAttemptList :attempts="result.attempts" /></details>
      <details class="debug-block"><summary>{{ t('debug') }}</summary><pre>{{ JSON.stringify(result.debug, null, 2) }}</pre></details>
    </template>
  </section>
</template>

<style scoped>
.playground-output { min-width: 0; }
.result-metrics > div { grid-template-columns: minmax(0, 1fr); align-content: space-between; }
.result-metrics span, .gw-playground-cost { display: flex; align-items: center; overflow-wrap: anywhere; }
.result-metrics :deep(.setting-help), .gw-playground-cost :deep(.setting-help) { margin-block: -5px; }
</style>

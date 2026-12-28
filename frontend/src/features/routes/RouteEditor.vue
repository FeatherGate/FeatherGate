<script setup lang="ts">
import { routeText as t } from '../../i18n/messages/routes.ts'
import { computed, reactive, ref } from 'vue'
import { textConversationSource } from '../../capabilities.ts'
import ModalDialog from '../../components/ModalDialog.vue'
import { useDirty } from '../../dirty.ts'
import type { MetadataSource, Route } from '../../types.ts'
import { editedState, metadataForm, routeForm, updatePayload, type Changes, type InheritedField } from './routeForm.ts'
import RouteMetadataFields from './RouteMetadataFields.vue'
import RoutePriceFields from './RoutePriceFields.vue'
import RouteTimeoutFields from './RouteTimeoutFields.vue'

const props = defineProps<{ route: Route; saving: boolean; error: string }>()
const emit = defineEmits<{ close: []; save: [payload: ReturnType<typeof updatePayload>]; failed: [reason: unknown] }>()

const form = reactive(routeForm(props.route))
const changes = ref<Changes>({})
const payload = () => updatePayload(form, props.route, changes.value)
const { dirty } = useDirty(() => editedState(form, payload), ['supported_reasoning_efforts'])

const notes = computed(() => {
  const limitSources: Record<MetadataSource, string> = { manual: t('manual'), upstream: t('catalog'), documentation: t('documentation'), unknown: t('unknown') }
  const sources = props.route.metadata_sources
  const source = (name: 'streaming' | 'tools' | 'reasoning' | 'input_image' | 'input_audio' | 'output_image') => t('source', { source: sources?.[name] ?? 'unknown' })
  const limit = (name: 'context_window' | 'max_output') => t('source', { source: limitSources[sources?.[name] ?? 'unknown'] ?? sources?.[name] })
  return {
    text_conversation: t('chatSource', { source: textConversationSource(sources) }),
    streaming: source('streaming'), tools: source('tools'), reasoning: source('reasoning'), input_image: source('input_image'), input_audio: source('input_audio'),
    output_image: t('imageSource', { source: source('output_image') }),
    context_window_tokens: t('contextSource', { source: limit('context_window') }),
    max_output_tokens: limit('max_output'),
    reasoning_efforts_unknown: t('unknownEfforts'),
  }
})

function edited(field: InheritedField) {
  changes.value[field] = 'manual'
  // Without a list of its own, the route has nothing to map.
  if (field === 'reasoning_efforts' && !form.reasoning_efforts_known) changes.value.reasoning_effort_map = 'upstream'
}

function restoreDefaults() {
  const defaults = metadataForm(props.route.upstream_defaults)
  Object.assign(form, defaults)
  changes.value = {
    streaming: 'upstream', tools: 'upstream', reasoning: 'upstream', input_image: 'upstream', input_audio: 'upstream', output_image: 'upstream', text_conversation: 'upstream',
    context_window_tokens: 'upstream', max_output_tokens: 'upstream', reasoning_efforts: 'upstream', reasoning_effort_map: 'upstream',
  }
}

function save() {
  let body
  try { body = payload() } catch (reason) { return emit('failed', reason) }
  emit('save', body)
}
</script>

<template>
  <ModalDialog wide :busy="saving" :dirty="dirty" :error="error" :title="t('editTitle', { alias: route.route_alias })" @close="emit('close')">
    <form id="route-form" class="form-stack" @submit.prevent="save">
      <div class="read-only-box"><span>{{ t('upstreamModel') }}</span><code>{{ route.upstream_model }}</code><small>{{ t('modelHint') }}</small></div>
      <div class="privacy-note"><strong>{{ t('defaults') }}</strong><span>{{ t('defaultsHint') }}</span><button class="button button--small button--secondary" type="button" @click="restoreDefaults">{{ t('restore') }}</button></div>
      <label>{{ t('alias') }}<input v-model.trim="form.route_alias" required></label>
      <div class="toggle-grid">
        <label class="toggle-row"><input v-model="form.enabled" type="checkbox"><span><strong>{{ t('enable') }}</strong><small>{{ t('disabledHint') }}</small></span></label>
        <label class="toggle-row"><input v-model="form.public_visible" type="checkbox"><span><strong>{{ t('direct') }}</strong><small>{{ t('directHint') }}</small></span></label>
      </div>
      <RoutePriceFields :form="form" />
      <RouteMetadataFields :form="form" :legend="t('overrides')" :notes="notes" @edit="edited">
        <template #capabilities><p class="muted">{{ t('overridesHint') }}</p></template>
      </RouteMetadataFields>
      <RouteTimeoutFields :form="form" />
    </form>
    <template #footer><button class="button button--quiet" type="button" @click="emit('close')">{{ t('cancel') }}</button><button class="button button--primary" form="route-form" :disabled="saving">{{ saving ? t('saving') : t('save') }}</button></template>
  </ModalDialog>
</template>

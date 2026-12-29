<script setup lang="ts">
import { routeText as t } from '../../i18n/messages/routes.ts'
import { computed, reactive, ref } from 'vue'
import { textConversationSource } from '../../capabilities.ts'
import ModalDialog from '../../components/ModalDialog.vue'
import { useDirty } from '../../dirty.ts'
import type { Route } from '../../types.ts'
import { editedState, metadataForm, routeForm, updatePayload, type Changes, type InheritedField } from './routeForm.ts'
import RouteBasics from './RouteBasics.vue'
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
  const sources = props.route.metadata_sources
  const names: Record<string, string> = {
    manual: t('manual'), upstream: t('catalog'), documentation: t('documentation'), unknown: t('unknown'), mixed: t('mixed'),
  }
  function note(field: InheritedField, original?: string) {
    const change = changes.value[field]
    if (!change) {
      const source = names[original ?? 'unknown'] ?? t('unknown')
      return { source, badge: original === 'manual' || original === 'mixed' ? source : undefined }
    }
    const emptyLimit = (field === 'context_window_tokens' || field === 'max_output_tokens') && form[field] === ''
    const noLevels = (field === 'reasoning_efforts' || field === 'reasoning_effort_map') && !form.reasoning_efforts_known
    return change === 'upstream' || emptyLimit || noLevels
      ? { source: t('inherited') }
      : { source: t('manual'), badge: t('manual') }
  }
  return {
    text_conversation: note('text_conversation', textConversationSource(sources)),
    streaming: note('streaming', sources?.streaming),
    tools: note('tools', sources?.tools),
    reasoning: note('reasoning', sources?.reasoning),
    input_image: note('input_image', sources?.input_image),
    input_audio: note('input_audio', sources?.input_audio),
    output_image: note('output_image', sources?.output_image),
    context_window_tokens: note('context_window_tokens', sources?.context_window),
    max_output_tokens: note('max_output_tokens', sources?.max_output),
    reasoning_efforts: note('reasoning_efforts', sources?.reasoning_efforts),
    reasoning_effort_map: note('reasoning_effort_map', sources?.reasoning_effort_map),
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
    <form id="route-form" class="form-stack editor-form" @submit.prevent="save">
      <RouteBasics :form="form" :upstream-model="route.upstream_model" />
      <RoutePriceFields :form="form" />
      <RouteMetadataFields :form="form" :legend="t('overrides')" :notes="notes" @edit="edited" @restore="restoreDefaults" />
      <RouteTimeoutFields :form="form" />
    </form>
    <template #footer><button class="button button--quiet" type="button" @click="emit('close')">{{ t('cancel') }}</button><button class="button button--primary" form="route-form" :disabled="saving">{{ saving ? t('saving') : t('save') }}</button></template>
  </ModalDialog>
</template>

<script setup lang="ts">
import { providerText as t } from '../../i18n/messages/providers.ts'
import { computed, reactive, ref } from 'vue'
import ModalDialog from '../../components/ModalDialog.vue'
import { useDirty } from '../../dirty.ts'
import type { DiscoveredModel, Route } from '../../types.ts'
import { defaultPrices } from '../routes/pricing.ts'
import { createPayload, discoveredForm, editedState, newRouteForm, type InheritedField } from '../routes/routeForm.ts'
import RouteMetadataFields from '../routes/RouteMetadataFields.vue'
import RoutePriceFields from '../routes/RoutePriceFields.vue'
import RouteTimeoutFields from '../routes/RouteTimeoutFields.vue'
import DocumentedPriceNote from './DocumentedPriceNote.vue'

const props = defineProps<{ model: DiscoveredModel; routes: Route[]; warning: string; saving: boolean; blocked: boolean; unread: boolean; error: string }>()
const emit = defineEmits<{ close: []; create: [payload: ReturnType<typeof createPayload>]; failed: [reason: unknown]; reread: [] }>()

const form = reactive(newRouteForm(props.model))
const textConversationEdited = ref(false)
const payload = () => createPayload(form, props.model, textConversationEdited.value)
const { dirty } = useDirty(() => editedState(form, payload), ['supported_reasoning_efforts'])
const conflict = computed(() => props.routes.find((route) => route.route_alias === form.route_alias.trim()))

const limitNote = (value?: number | null) => (value == null ? t('unknownLimit') : t('detectedLimit'))
const notes = computed(() => ({
  text_conversation: t('textNote'),
  input_image: t('imageNote'),
  input_audio: t('audioNote'),
  output_image: t('generationNote'),
  context_window_tokens: limitNote(props.model.context_window_tokens),
  max_output_tokens: limitNote(props.model.max_output_tokens),
  reasoning_efforts_unknown: t('effortsNote'),
}))

function edited(field: InheritedField) {
  if (field === 'text_conversation') textConversationEdited.value = true
}

function restoreDefaults() {
  Object.assign(form, discoveredForm(props.model), defaultPrices(props.model))
  textConversationEdited.value = false
}

function create() {
  let body
  try { body = payload() } catch (reason) { return emit('failed', reason) }
  emit('create', body)
}
</script>

<template>
  <ModalDialog wide :busy="saving" :dirty="dirty" :error="error" :title="t('enableTitle', { model: model.upstream_model })" @close="emit('close')">
    <form id="enable-model-form" class="form-stack" @submit.prevent="create">
      <div class="privacy-note"><strong>{{ t('metadata') }}</strong><span>{{ t('metadataHint') }}</span><button class="button button--small button--secondary" type="button" @click="restoreDefaults">{{ t('restore') }}</button></div>
      <p v-if="warning" class="inline-warning" role="status">{{ warning }}</p>
      <DocumentedPriceNote :model="model" />
      <label>{{ t('alias') }}<input v-model.trim="form.route_alias" required spellcheck="false"><small>{{ t('aliasHint', { model: model.upstream_model }) }}</small></label>
      <p v-if="conflict" class="form-error" role="alert">{{ t('conflict', { provider: conflict.provider_name, model: conflict.upstream_model }) }}</p>
      <div class="toggle-grid">
        <label class="toggle-row"><input v-model="form.enabled" type="checkbox"><span><strong>{{ t('enableNow') }}</strong><small>{{ t('enableHint') }}</small></span></label>
        <label class="toggle-row"><input v-model="form.public_visible" type="checkbox"><span><strong>{{ t('publicNow') }}</strong><small>{{ t('publicHint') }}</small></span></label>
      </div>
      <RoutePriceFields :form="form" />
      <RouteMetadataFields :form="form" :legend="t('capabilities')" :notes="notes" @edit="edited">
        <template #efforts><p class="muted">{{ t('mappingHint') }}</p></template>
      </RouteMetadataFields>
      <RouteTimeoutFields :form="form" />
    </form>
    <template #footer><button v-if="unread" class="button button--secondary" type="button" @click="emit('reread')">{{ t('reload') }}</button><button class="button button--quiet" type="button" @click="emit('close')">{{ t('cancel') }}</button><button class="button button--primary" form="enable-model-form" :disabled="saving || blocked || Boolean(conflict)">{{ saving ? t('creating') : t('createRoute') }}</button></template>
  </ModalDialog>
</template>

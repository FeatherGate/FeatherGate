<script setup lang="ts">
import { providerText as t } from '../../i18n/messages/providers.ts'
import { routeText } from '../../i18n/messages/routes.ts'
import { computed, reactive, ref } from 'vue'
import { independentCapabilityKeys } from '../../capabilities.ts'
import ModalDialog from '../../components/ModalDialog.vue'
import { useDirty } from '../../dirty.ts'
import type { DiscoveredModel, Route } from '../../types.ts'
import { defaultPrices } from '../routes/pricing.ts'
import { createPayload, discoveredForm, editedState, newRouteForm, type InheritedField } from '../routes/routeForm.ts'
import RouteBasics from '../routes/RouteBasics.vue'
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

const notes = computed(() => {
  const initial = discoveredForm(props.model)
  const manual = { source: routeText('manual'), badge: routeText('manual') }
  const inherited = { source: routeText('inherited') }
  const detected = { source: routeText('detected') }
  function limitNote(field: 'context_window_tokens' | 'max_output_tokens') {
    if (form[field] === '') return inherited
    return form[field] === initial[field] ? detected : manual
  }
  return {
    ...Object.fromEntries(independentCapabilityKeys.map(field => [field, form[field] === initial[field] ? inherited : manual])),
    text_conversation: textConversationEdited.value ? manual : inherited,
    context_window_tokens: limitNote('context_window_tokens'),
    max_output_tokens: limitNote('max_output_tokens'),
  }
})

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
    <form id="enable-model-form" class="form-stack editor-form" @submit.prevent="create">
      <p v-if="warning" class="inline-warning" role="status">{{ warning }}</p>
      <RouteBasics creating :form="form" :upstream-model="model.upstream_model">
        <p v-if="conflict" class="form-error" role="alert">{{ t('conflict', { provider: conflict.provider_name, model: conflict.upstream_model }) }}</p>
      </RouteBasics>
      <RoutePriceFields :form="form">
        <DocumentedPriceNote :model="model" />
      </RoutePriceFields>
      <RouteMetadataFields creating :form="form" :legend="t('capabilities')"
        :notes="notes"
        @edit="edited" @restore="restoreDefaults" />
      <RouteTimeoutFields :form="form" />
    </form>
    <template #footer><button v-if="unread" class="button button--secondary" type="button" @click="emit('reread')">{{ t('reload') }}</button><button class="button button--quiet" type="button" @click="emit('close')">{{ t('cancel') }}</button><button class="button button--primary" form="enable-model-form" :disabled="saving || blocked || Boolean(conflict)">{{ saving ? t('creating') : t('createRoute') }}</button></template>
  </ModalDialog>
</template>

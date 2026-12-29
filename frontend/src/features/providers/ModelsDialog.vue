<script setup lang="ts">
import { providerText as t } from '../../i18n/messages/providers.ts'
import FormField from '../../components/FormField.vue'
import ModalDialog from '../../components/ModalDialog.vue'
import SettingHelp from '../../components/SettingHelp.vue'
import StatusPill from '../../components/StatusPill.vue'
import TableWrap from '../../components/TableWrap.vue'
import { formatDate, formatNumber } from '../../format.ts'
import { busy, modelsFor, running } from '../../providerWork.ts'
import type { Provider } from '../../types.ts'
import type { useModelCatalog } from './catalog.ts'
import ModelSource from './ModelSource.vue'
import { shortened, syncError } from './sync.ts'

const props = defineProps<{ catalog: ReturnType<typeof useModelCatalog> }>()
const emit = defineEmits<{ cleanup: [provider: Provider]; sync: [provider: Provider] }>()
const {
  shownProvider, models, modelLoading, modelLocked, modelError, modelNotice, enabledNotice,
  loadModels, addManualModel, manualModel, modelSearch, shownModels, removeModel, openEnableModel,
} = props.catalog

// Exact, unlike the rounded limits in the Routes table.
function formatTokenCount(value?: number | null) {
  if (value == null) return t('unknown')
  if (value >= 1_000_000 && value % 1_000_000 === 0) return `${value / 1_000_000}M`
  if (value >= 1_000 && value % 1_000 === 0) return `${value / 1_000}k`
  return formatNumber(value)
}
</script>

<template>
  <ModalDialog v-if="shownProvider" wide :dirty="manualModel !== ''" :title="t('discoveredTitle', { name: shownProvider.name })" @close="modelsFor = null">
    <div v-if="syncError(shownProvider)" class="gw-pages-sync-notice" role="alert">
      <strong>{{ t('lastFailure', { time: formatDate(shownProvider.last_sync_at) }) }}</strong>
      <span :title="shownProvider.last_sync_error">{{ shortened(syncError(shownProvider)) }}</span>
      <small>{{ t('previousSync') }}</small>
    </div>
    <div class="catalog-toolbar">
      <div class="catalog-help">
        <strong>{{ t('syncHelp') }}</strong>
        <SettingHelp :label="t('syncRules')" :text="t('syncRulesHelp')" />
      </div>
      <button class="button button--secondary" type="button" :disabled="modelLoading || running.size > 0" @click="emit('cleanup', shownProvider)">{{ t('batch') }}</button>
    </div>
    <p v-if="shownProvider.model_owner" class="muted">{{ t('owner') }}<strong>{{ shownProvider.model_owner }}</strong>{{ t('sourceOnly') }}</p>
    <p v-if="models.some(model => model.route)" class="inline-warning">{{ t('disableHelp') }}</p>
    <div v-if="modelError" class="page-error"><p class="form-error" role="alert">{{ modelError }}</p><button class="button button--small button--secondary" type="button" :disabled="modelLoading || busy(shownProvider.id)" @click="loadModels()">{{ t('reload') }}</button></div>
    <p v-if="modelNotice || enabledNotice" class="inline-warning" role="status">{{ modelNotice || enabledNotice }}</p>
    <form class="form-stack editor-form manual-model" autocomplete="off" @submit.prevent="addManualModel">
      <FormField :label="t('manualName')" :help="t('manualHint')" v-slot="control">
        <input v-bind="control" v-model.trim="manualModel" required spellcheck="false" :placeholder="t('modelExample')" />
      </FormField>
      <button class="button button--secondary" type="submit" :disabled="busy(shownProvider.id)">{{ running.get(shownProvider.id) === 'add' ? t('adding') : t('addManual') }}</button>
    </form>
    <p v-if="manualModel && models.some(model => model.upstream_model === manualModel && model.source === 'discovered')" class="inline-warning" role="status">{{ t('manualTakeover') }}</p>
    <div v-if="models.length" class="model-search">
      <input v-model.trim="modelSearch" class="search-input" type="search" spellcheck="false" :placeholder="t('search')" :aria-label="t('search')">
      <span class="muted">{{ modelSearch ? t('matches', { shown: shownModels.length, total: models.length }) : t('count', { total: models.length }) }}</span>
    </div>
    <TableWrap>
      <table>
        <thead><tr><th>{{ t('upstreamModel') }}</th><th>{{ t('source') }}</th><th>{{ t('capacity') }}</th><th>{{ t('levels') }}</th><th>{{ t('status') }}</th><th>{{ t('lastSeen') }}</th><th class="align-right">{{ t('actions') }}</th></tr></thead>
        <tbody>
          <tr v-for="model in shownModels" :key="model.id">
            <td>
              <code>{{ model.upstream_model }}</code>
              <a v-if="model.route" class="gw-model-route" :class="{ 'is-disabled': model.route.enabled === false }" :href="modelLocked(model.id) ? undefined : `#/routes?q=${encodeURIComponent(model.route.route_alias)}`" :title="modelLocked(model.id) ? t('checkRoute') : t(model.route.enabled === false ? 'openDisabled' : 'openRoute', { alias: model.route.route_alias })"><span class="gw-model-route-label">Route</span><span class="gw-model-route-alias">{{ model.route.route_alias }}</span></a>
            </td>
            <ModelSource :model="model" />
            <td><strong>{{ formatTokenCount(model.context_window_tokens) }}</strong><small class="table-subline">{{ t('output', { limit: formatTokenCount(model.max_output_tokens) }) }}</small></td>
            <td><span v-if="model.supported_reasoning_efforts?.length" class="mono">{{ model.supported_reasoning_efforts.join(' · ') }}</span><span v-else class="muted">{{ t('unknown') }}</span></td>
            <td><StatusPill :value="model.route ? (model.route.available ? 'available' : 'unavailable') : (model.missing_streak >= 3 ? 'unavailable' : 'available')" /><small v-if="model.missing_streak" class="table-subline">{{ t('missing', { count: model.missing_streak }) }}</small></td>
            <td>{{ formatDate(model.last_seen_at) }}</td>
            <td class="align-right">
              <div class="model-actions">
                <button v-if="model.route" class="text-button text-button--danger" type="button" :disabled="modelLoading || busy(shownProvider.id) || modelLocked(model.id)" @click="removeModel(model, false)">{{ running.get(shownProvider.id) === `remove ${model.id}` ? t('working') : t('disable') }}</button>
                <button v-else class="button button--small button--secondary" type="button" :disabled="modelLoading || busy(shownProvider.id) || modelLocked(model.id)" @click="openEnableModel(model)">{{ running.get(shownProvider.id) === `probe ${model.id}` ? t('probing') : t('enable') }}</button>
                <button v-if="model.missing_streak > 0" class="text-button text-button--danger" type="button" :disabled="modelLoading || busy(shownProvider.id) || modelLocked(model.id)" @click="removeModel(model, true)">{{ running.get(shownProvider.id) === `remove ${model.id}` ? t('working') : t('deleteMissing') }}</button>
              </div>
            </td>
          </tr>
          <tr v-if="models.length && !shownModels.length"><td colspan="7" class="empty-cell">{{ t('noMatches', { search: modelSearch }) }}</td></tr>
          <tr v-if="!modelLoading && !modelError && !models.length"><td colspan="7" class="empty-cell">{{ t('noDiscovered') }}</td></tr>
        </tbody>
      </table>
    </TableWrap>
    <template #footer><button class="button button--secondary" type="button" :disabled="busy(shownProvider.id)" @click="emit('sync', shownProvider)">{{ t('syncNow') }}</button><button class="button button--quiet" type="button" @click="modelsFor = null">{{ t('close') }}</button></template>
  </ModalDialog>
</template>

<style scoped>
.catalog-toolbar, .catalog-help { display: flex; align-items: center; gap: 6px; }
.catalog-toolbar { flex-wrap: wrap; justify-content: space-between; gap: 10px; font-size: 14px; }
.catalog-toolbar .button { white-space: normal; }
.manual-model { grid-template-columns: minmax(0, 1fr) auto; align-items: end; margin: 16px 0; }
@media (max-width: 600px) {
  .manual-model { grid-template-columns: minmax(0, 1fr); }
}
.model-search { display: flex; flex-wrap: wrap; align-items: center; gap: 8px 12px; margin: 20px 0 10px; }
.model-search .search-input { flex: 0 1 320px; width: auto; min-width: 0; }
.model-actions { display: flex; flex-direction: column; align-items: flex-end; gap: 8px; white-space: nowrap; }
</style>

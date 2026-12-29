<script setup lang="ts">
import FormField from '../../components/FormField.vue'
import { logText as l } from '../../i18n/messages/requestFilters.ts'
import { requestsText as t } from '../../i18n/messages/requests.ts'
import { businessTimeZone, displayTimeZone, formatBound } from '../../i18n/time.ts'
import { computed, ref } from 'vue'
import { dimensions, valueLabel } from '../usage/labels.ts'
import { endpoints, inputTime, results, type FilterName, type FilterOptions, type RequestFilters } from './filters.ts'

const props = defineProps<{ filters: RequestFilters; applied: RequestFilters; options: FilterOptions; unavailable: boolean }>()
const emit = defineEmits<{ retry: []; apply: []; reset: []; remove: [name: FilterName] }>()

const expanded = ref<boolean>()
const open = computed(() => expanded.value ?? (active.value.length > 0 || Object.values(props.filters).some(Boolean)))
const zone = computed(() => displayTimeZone.value === businessTimeZone ? t('shanghai') : displayTimeZone.value)
const pickers = computed((): Array<{ label: string; help: string; name: 'key_id' | 'group_id' | 'route_id' | 'provider_id'; options: keyof FilterOptions }> => [
  { label: t('key'), name: 'key_id', help: l('keyHelp'), options: 'keys' },
  { label: 'Model Group', name: 'group_id', help: l('groupHelp'), options: 'groups' },
  { label: t('route'), name: 'route_id', help: l('routeHelp'), options: 'routes' },
  { label: 'Provider', name: 'provider_id', help: l('providerHelp'), options: 'providers' },
])

const active = computed(() => {
  const f = props.applied
  const tags: Array<{ name: FilterName; text: string }> = []
  function tag(name: FilterName, label: string, value = f[name]) {
    if (f[name]) tags.push({ name, text: `${label} · ${value}` })
  }
  tag('from', t('start'), formatBound(f.from))
  tag('to', f.end_exclusive ? t('endExclusive') : t('endInclusive'), formatBound(f.to))
  for (const picker of pickers.value) {
    const id = f[picker.name]
    const item = props.options[picker.options].find((item) => String(item.id) === id)
    tag(picker.name, picker.label, item ? `${item.name} (#${id})` : `ID ${id}`)
  }
  tag('key_name', t('keyName'))
  tag('route_alias', t('routeName'), valueLabel('route', f.route_alias, !!f.distinct_names))
  tag('provider_name', t('providerName'), valueLabel('provider', f.provider_name, !!f.distinct_names))
  tag('status', t('result'), results.value.find(([value]) => value === f.status)?.[1])
  tag('fallback', l('fallback'), f.fallback === 'true' ? t('happened') : t('didNotHappen'))
  tag('http_status', t('http'))
  for (const name of ['endpoint', 'source', 'model', 'cost_type', 'effort', 'delivery', 'stream_outcome', 'failure_kind'] as const) {
    tag(name, dimensions[name], valueLabel(name, f[name]))
  }
  return tags
})

function editTime(name: 'from' | 'to', event: Event) {
  const value = (event.target as HTMLInputElement).value
  props.filters[name] = value
  props.filters[name === 'from' ? 'fromInvalidZone' : 'toInvalidZone'] = ''
  if (name === 'to' && !value) props.filters.end_exclusive = ''
}
</script>

<template>
  <section class="panel filter-panel gw-pages-filters">
    <button class="text-button gw-pages-filter-toggle filter-expander" type="button" :aria-expanded="open" aria-controls="gw-pages-filter-fields" @click="expanded = !open">{{ t('filters', { count: active.length }) }}</button>
    <div v-if="active.length" class="request-tags" role="group" :aria-label="t('applied')">
      <button v-for="tag in active" :key="tag.name" type="button" :data-filter="tag.name" :aria-label="t('remove', { text: tag.text })" @click="emit('remove', tag.name)">{{ tag.text }} <span aria-hidden="true">×</span></button>
    </div>
    <div id="gw-pages-filter-fields" :hidden="!open">
      <fieldset>
        <legend>{{ l('scope') }}</legend>
        <div class="log-fields log-fields--time">
          <FormField v-for="bound in (['from', 'to'] as const)" :key="bound" class="request-time"
            :label="t(bound, { zone })" :help="l(bound === 'from' ? 'startHelp' : 'endHelp')" v-slot="control">
            <input v-bind="control" :value="inputTime(filters[bound])" type="datetime-local" step="0.001" @input="editTime(bound, $event)" />
          </FormField>
          <FormField :label="t('source')" :help="l('sourceHelp')" v-slot="control">
            <select v-bind="control" v-model="filters.source">
              <option value="">{{ t('all') }}</option>
              <option value="api">{{ t('publicApi') }}</option>
              <option value="playground">Playground</option>
              <option v-if="filters.source && !['api', 'playground'].includes(filters.source)" :value="filters.source">{{ filters.source }}</option>
            </select>
          </FormField>
          <FormField :label="t('endpoint')" :help="l('endpointHelp')" v-slot="control">
            <select v-bind="control" v-model="filters.endpoint" @change="emit('apply')">
              <option v-for="[value, name] in endpoints" :key="value" :value="value">{{ name }}</option>
              <option v-if="!endpoints.some(([value]) => value === filters.endpoint)" :value="filters.endpoint">{{ filters.endpoint }}</option>
            </select>
          </FormField>
        </div>
        <label v-if="filters.to" class="exclusive"><input type="checkbox" :checked="!!filters.end_exclusive" @change="filters.end_exclusive = filters.end_exclusive ? '' : 'true'">{{ t('excludeEnd') }}</label>
      </fieldset>
      <p v-if="filters.fromInvalidZone || filters.toInvalidZone" class="inline-warning" role="status">{{ t('reenterTime', { zone: filters.fromInvalidZone || filters.toInvalidZone }) }}</p>
      <fieldset>
        <legend>{{ l('routing') }}</legend>
        <p v-if="unavailable" class="inline-warning" role="status">
          {{ l('optionFailure') }} <button type="button" class="text-button" @click="emit('retry')">{{ l('retry') }}</button>
        </p>
        <div class="log-fields">
          <FormField v-for="picker in pickers" :key="picker.name" :label="picker.label" :help="picker.help" v-slot="control">
            <select v-bind="control" v-model="filters[picker.name]">
              <option value="">{{ t('all') }}</option>
              <option v-if="filters[picker.name] && !options[picker.options].some(item => String(item.id) === filters[picker.name])" :value="filters[picker.name]">ID {{ filters[picker.name] }}</option>
              <option v-for="item in options[picker.options]" :key="item.id" :value="String(item.id)">{{ item.name }}</option>
            </select>
          </FormField>
        </div>
      </fieldset>
      <fieldset>
        <legend>{{ l('outcome') }}</legend>
        <div class="log-fields">
          <FormField :label="t('model')" :help="l('modelHelp')" v-slot="control">
            <input v-bind="control" v-model="filters.model" :placeholder="t('modelExample')" />
          </FormField>
          <FormField :label="t('result')" :help="t('filterNote')" v-slot="control">
            <select v-bind="control" v-model="filters.status"><option v-for="[value, name] in results" :key="value" :value="value">{{ name }}</option></select>
          </FormField>
          <FormField :label="l('fallback')" :help="l('fallbackHelp')" v-slot="control">
            <select v-bind="control" v-model="filters.fallback">
              <option value="">{{ t('all') }}</option>
              <option value="true">{{ t('happened') }}</option>
              <option value="false">{{ t('didNotHappen') }}</option>
            </select>
          </FormField>
          <FormField :label="t('http')" :help="l('httpHelp')" v-slot="control">
            <input v-bind="control" v-model.trim="filters.http_status" inputmode="numeric" :placeholder="t('httpExample')" />
          </FormField>
        </div>
      </fieldset>
      <div class="filter-actions">
        <button class="button button--quiet" type="button" @click="emit('reset')">{{ t('reset') }}</button>
        <button class="button button--primary" type="button" @click="emit('apply')">{{ t('apply') }}</button>
      </div>
    </div>
  </section>
</template>

<style scoped>
.request-tags { display: flex; flex-wrap: wrap; gap: 6px; margin: 4px 0 8px; }
.request-tags button {
  max-width: 100%; padding: 4px 8px; border: 1px solid var(--line); border-radius: 8px;
  background: var(--gw-surface-2); color: var(--gw-ink-2); font-size: 12px; text-align: left; overflow-wrap: anywhere;
}
.request-tags button:hover { border-color: var(--accent); color: var(--accent-dark); }
.request-tags span { margin-left: 4px; }
.gw-pages-filters { container: log-filters / inline-size; }
fieldset { padding: 0; border: 0; margin: 12px 0 18px; }
legend { padding: 0; margin-bottom: 10px; font-size: 14px; }
.log-fields { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: 14px; align-items: end; }
.log-fields--time { grid-template-columns: 1.35fr 1.35fr .8fr 1.15fr; }
.log-fields :is(input, select) { min-width: 0; width: 100%; }
.exclusive { display: inline-flex; align-items: center; gap: 6px; font-size: 13px; margin-top: 10px; }
.exclusive input { width: auto; min-height: 0; }
@container log-filters (max-width: 990px) {
  .log-fields--time { grid-template-columns: repeat(2, minmax(0, 1fr)); }
}
@container log-filters (max-width: 780px) {
  .log-fields { grid-template-columns: repeat(2, minmax(0, 1fr)); }
}
@container log-filters (max-width: 550px) {
  .request-time { grid-column: 1 / -1; }
  .log-fields { gap: 12px; }
}
@container log-filters (max-width: 310px) {
  .log-fields { grid-template-columns: minmax(0, 1fr); }
}
</style>

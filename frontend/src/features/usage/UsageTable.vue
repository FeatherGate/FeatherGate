<script setup lang="ts">
import { usageText as t } from '../../i18n/messages/usage.ts'
import { computed } from 'vue'
import SettingHelp from '../../components/SettingHelp.vue'
import TableWrap from '../../components/TableWrap.vue'
import { formatNumber } from '../../format.ts'
import { dimensionOptions, dimensions, NONE, routePrice, valueLabel } from './labels.ts'
import { sortRows, usageColumns, usageCSV } from './table.ts'
import type { Dimension, UsageData, UsageRow } from './types.ts'
import UsageChange from './UsageChange.vue'
import UsageSelect from './UsageSelect.vue'
import { drillInto, requestsHref, shanghaiDate, type UsageView } from './view.ts'

const props = defineProps<{ view: UsageView; data: UsageData }>()
const emit = defineEmits<{ change: [change: Partial<UsageView>] }>()

const columns = computed(() => usageColumns(props.view.metric, props.view.group))
const rows = computed(() => sortRows(props.data.rows, props.view, columns.value))
const grouping = computed(() => [props.view.group, props.view.group2].filter((dimension): dimension is Dimension => dimension !== ''))

function names(row: UsageRow) {
  return grouping.value.map((dimension, index) => {
    const value = (index ? row.group2 : row.group) ?? ''
    const route = props.data.routes?.[value]
    const note = dimension === 'route' && value !== NONE ? [route?.provider, routePrice(route)].filter(Boolean).join(' · ') : ''
    return { dimension, label: valueLabel(dimension, value, !props.view.legacyNames), note }
  })
}

function setGroup(group: string) {
  emit('change', { group: group as Dimension, group2: props.view.group2 === group ? '' : props.view.group2 })
}

function sortBy(key: string) {
  emit('change', props.view.sort === key ? { desc: !props.view.desc } : { sort: key, desc: true })
}

function exportCSV() {
  const from = Date.parse(props.data.range.from)
  const to = Date.parse(props.data.range.to) - 1
  const url = URL.createObjectURL(new Blob([usageCSV(props.view, props.data.rows)], { type: 'text/csv;charset=utf-8' }))
  const link = document.createElement('a')
  link.href = url
  link.download = `gateway-usage-${shanghaiDate(from)}-${shanghaiDate(to)}-${grouping.value.join('-')}.csv`
  link.click()
  // Firefox and Safari may start reading the blob after click() returns.
  window.setTimeout(() => URL.revokeObjectURL(url), 1000)
}
</script>

<template>
  <section class="panel gw-usage-table">
    <header class="panel-header">
      <div>
        <h2>{{ t('detail') }} <SettingHelp :label="t('detail')" :text="t('detailHelp')" /></h2>
        <p :class="{ truncated: data.rows_truncated }">{{ t('rows', { n: formatNumber(rows.length), limit: data.rows_truncated ? t('truncated') : '' }) }}</p>
      </div>
      <div class="gw-usage-controls">
        <UsageSelect :label="t('group')" :help="t('groupHelp')" :value="view.group" :options="dimensionOptions()" @change="setGroup" />
        <UsageSelect :label="t('secondary')" :help="t('secondaryHelp')" :value="view.group2" :options="[['', t('noSecondary')], ...dimensionOptions([view.group])]" @change="emit('change', { group2: $event as Dimension | '' })" />
        <button type="button" class="button button--small button--secondary" :disabled="!rows.length" @click="exportCSV">{{ data.rows_truncated ? t('exportTruncated') : t('export') }}</button>
      </div>
    </header>
    <TableWrap>
      <table>
        <thead>
          <tr>
            <th v-for="dimension in grouping" :key="dimension">{{ dimensions[dimension] }}</th>
            <th v-for="column in columns" :key="column.key" class="gw-num" :aria-sort="view.sort !== column.key ? 'none' : view.desc ? 'descending' : 'ascending'" :title="column.title">
              <button type="button" class="gw-usage-sort" @click="sortBy(column.key)">{{ column.label }}</button>
            </th>
            <th class="align-right">{{ t('logs') }}</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="row in rows" :key="`${row.group}\u0000${row.group2 ?? ''}`">
            <td v-for="name in names(row)" :key="name.dimension" class="gw-req-cell gw-usage-name">
              <button type="button" class="gw-usage-drill" :title="t('only')" @click="emit('change', drillInto(view, row))">
                <span class="gw-req-line" :title="name.label"><strong>{{ name.label }}</strong></span>
                <small v-if="name.note" class="table-subline gw-req-line" :title="name.note">{{ name.note }}</small>
              </button>
            </td>
            <td v-for="{ key, cell } in columns.map((column) => ({ key: column.key, cell: column.cell(row) }))" :key="key" class="gw-num">
              <UsageChange v-if="cell.change" :change="cell.change" :title="cell.title" />
              <span v-else-if="cell.muted || cell.title !== undefined" :class="{ muted: cell.muted }" :title="cell.title">{{ cell.text }}</span>
              <template v-else>{{ cell.text }}</template>
              <small v-if="cell.note" class="table-subline">{{ cell.note }}</small>
            </td>
            <td class="align-right"><a class="text-button" :href="requestsHref(view, data.range, row)">{{ t('view') }}</a></td>
          </tr>
          <tr v-if="!rows.length"><td :colspan="grouping.length + columns.length + 1" class="empty-cell">{{ t('empty') }}</td></tr>
        </tbody>
      </table>
    </TableWrap>
  </section>
</template>

<style scoped>
.gw-usage-table h2 { display: flex; align-items: center; gap: 2px; }
.gw-usage-table h2 :deep(.setting-help) { margin-block: -4px; }
.gw-usage-table .panel-header p.truncated { color: var(--amber); font-weight: 600; }
.gw-usage-drill > span { display: block; }
@media (max-width: 480px) {
  .gw-usage-controls > button { max-width: 100%; white-space: normal; }
}
</style>

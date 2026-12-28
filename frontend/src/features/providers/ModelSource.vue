<script setup lang="ts">
import { providerText as t } from '../../i18n/messages/providers.ts'
import { computed } from 'vue'
import { formatFullDate } from '../../format.ts'
import type { DiscoveredModel } from '../../types.ts'
import { modelSource } from './modelSource.ts'

const props = defineProps<{ model: DiscoveredModel }>()
const source = computed(() => modelSource(props.model))
</script>

<template>
  <td>
    <span>{{ source.label }}</span>
    <a v-if="source.url" :href="source.url" target="_blank" rel="noopener noreferrer" style="display:block;font-size:12px">{{ t('viewDocs') }}</a>
    <small v-if="source.fetched" :title="source.fetched" style="display:block;font-size:11px">{{ t('fetched', { when: formatFullDate(source.fetched) }) }}</small>
  </td>
</template>
